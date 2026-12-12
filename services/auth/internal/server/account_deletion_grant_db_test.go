package server

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A deletion proven with a password carries no Apple token, so an account
// with a Sign in with Apple identity keeps its authorization there. That is
// recorded - and only when the account has such an identity, which only a
// database can say. Opt-in like the statement test: set GGID_TEST_DATABASE_URL
// to a throwaway PostgreSQL built from deploy/migrations.
func TestAccountDeletion_RecordsAnAppleAuthorizationLeftStanding(t *testing.T) {
	url := os.Getenv("GGID_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-registered first: this one, registered now, closes the
	// pool after the rows are gone.
	t.Cleanup(func() { pool.Close() })

	tenant := uuid.New()
	withApple, without := uuid.New(), uuid.New()
	name := func(id uuid.UUID) string { return "grant-test-" + id.String()[:8] }
	for _, user := range []uuid.UUID{withApple, without} {
		if _, err := pool.Exec(ctx, `insert into users (id, tenant_id, username, email) values ($1, $2, $3, $4)`,
			user, tenant, name(user), name(user)+"@example.invalid"); err != nil {
			t.Fatalf("insert a user: %v", err)
		}
		// The identity rows go with their user (ON DELETE CASCADE).
		t.Cleanup(func() {
			if _, err := pool.Exec(ctx, `delete from users where id = $1`, user); err != nil {
				t.Errorf("delete the user: %v", err)
			}
		})
	}
	if _, err := pool.Exec(ctx, `insert into user_external_identities (user_id, provider, external_id) values ($1, 'apple', $2)`,
		withApple, "apple-sub-"+withApple.String()[:8]); err != nil {
		t.Fatalf("insert the Apple identity: %v", err)
	}

	h := &Handler{pool: pool}
	// What the deletion still has to do is read before its statements remove
	// the identity: for an account with an Apple identity, deleted on a
	// password, the authorization is left standing.
	pending := h.socialGrantPendingOf(ctx, withApple, tenant, nil)
	if pending == nil || !pending.standing || pending.grant != nil || pending.userUUID != withApple || pending.tenantUUID != tenant {
		t.Errorf("an account with an Apple identity: what is pending = %+v, want the authorization left standing for that account", pending)
	}
	if p := h.socialGrantPendingOf(ctx, without, tenant, nil); p != nil {
		t.Errorf("an account without an Apple identity: what is pending = %+v, want nothing", p)
	}
	// The lookup is the tenant's own: it runs behind the tenant's row-level
	// security, so under another tenant there is nothing. That holds for a
	// role the security applies to - as the service's is in production - and
	// cannot be seen from one it exempts (a superuser, as a throwaway test
	// database is often reached as).
	var exempt bool
	if err := pool.QueryRow(ctx, `select rolsuper or rolbypassrls from pg_roles where rolname = current_user`).Scan(&exempt); err != nil {
		t.Fatalf("read whether row-level security applies to this role: %v", err)
	}
	switch {
	case exempt:
		t.Log("row-level security does not apply to this role: the lookup under another tenant is not checked here")
	case h.socialGrantPendingOf(ctx, withApple, uuid.New(), nil) != nil:
		t.Error("under another tenant something is pending: the identity is not that tenant's to see")
	}

	// What is recorded for it is a failure, and its event is one this database
	// takes. The row is written inside a transaction that is rolled back: the
	// audit table keeps every row it is given (it is write-once).
	left := socialGrantOutcome{record: true, result: "failure", reason: socialGrantNoCode}
	event := socialGrantEvent(left, withApple, tenant)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	_, err = tx.Exec(ctx, `insert into audit_events (tenant_id, action, result, metadata, actor_id)
		values ($1, $2, $3, $4, $5)`,
		event.TenantID, event.Action, event.Result, event.Metadata, event.ActorID)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("the event is not one this database stores: %v", err)
	}
}
