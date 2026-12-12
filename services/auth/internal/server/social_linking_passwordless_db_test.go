package server

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only a database can say which account has a password. Opt-in like the
// statement tests: set GGID_TEST_DATABASE_URL to a throwaway PostgreSQL built
// from deploy/migrations.
func TestBindAccountHasNoPassword_ReadsTheDatabase(t *testing.T) {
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

	tenantID := uuid.New()
	withPassword, without := uuid.New(), uuid.New()
	name := func(id uuid.UUID) string { return "pwless-" + id.String()[:8] }
	mail := func(id uuid.UUID) string { return name(id) + "@example.invalid" }
	for _, user := range []uuid.UUID{withPassword, without} {
		if _, err := pool.Exec(ctx, `insert into users (id, tenant_id, username, email) values ($1, $2, $3, $4)`,
			user, tenantID, name(user), mail(user)); err != nil {
			t.Fatalf("insert a user: %v", err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(ctx, `delete from users where id = $1`, user); err != nil {
				t.Errorf("delete the user: %v", err)
			}
		})
	}
	if _, err := pool.Exec(ctx, `insert into credentials (tenant_id, user_id, type, identifier, secret) values ($1, $2, 'password', $3, 'a-hash-that-is-not-read')`,
		tenantID, withPassword, name(withPassword)); err != nil {
		t.Fatalf("insert the password: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `delete from credentials where tenant_id = $1`, tenantID); err != nil {
			t.Errorf("delete the password: %v", err)
		}
	})

	h := &Handler{pool: pool}
	if h.bindAccountHasNoPassword(ctx, tenantID, name(withPassword)) {
		t.Error("an account with a password was said to have none")
	}
	if !h.bindAccountHasNoPassword(ctx, tenantID, name(without)) {
		t.Error("an account without a password was not recognised")
	}
	if !h.bindAccountHasNoPassword(ctx, tenantID, mail(without)) {
		t.Error("the same account, named by its address, was not recognised")
	}
	if h.bindAccountHasNoPassword(ctx, tenantID, "no-such-account-"+name(without)) {
		t.Error("an identifier that names no account was said to be an account without a password")
	}
	// The lookup is the tenant's own. That holds for a role the row-level
	// security applies to, and cannot be seen from one it exempts (a
	// superuser, as a throwaway test database is often reached as).
	var exempt bool
	if err := pool.QueryRow(ctx, `select rolsuper or rolbypassrls from pg_roles where rolname = current_user`).Scan(&exempt); err != nil {
		t.Fatalf("read whether row-level security applies to this role: %v", err)
	}
	if !exempt && h.bindAccountHasNoPassword(ctx, uuid.New(), name(without)) {
		t.Error("under another tenant the account was seen")
	}
}
