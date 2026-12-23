package service

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	gerr "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/repository"
)

// MarkEmailVerified writes users and user_emails, two of the tables under
// row-level security. This test runs the statements for real, as the
// application role, which sees a tenant's rows only inside a transaction
// that names the tenant. It is opt-in: set GGID_TEST_DATABASE_URL to a
// throwaway PostgreSQL built from deploy/migrations, connected as a role
// that does not bypass row-level security (the all-in-one "ggid" role, not
// the superuser).
func TestMarkEmailVerified_UnderRowLevelSecurity(t *testing.T) {
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so that it runs last: the rows are removed while the
	// pool is still open.
	t.Cleanup(pool.Close)

	var bypasses bool
	if err := pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypasses); err != nil {
		t.Fatal(err)
	}
	if bypasses {
		t.Skip("the connection's role bypasses row-level security; connect as the application role to run this test")
	}
	svc := NewIdentityService(repository.NewPGRepository(pool))

	// Two tenants, one user with one address each, written the way the
	// application role has to write them: with the tenant named.
	tenantA, tenantB := uuid.New(), uuid.New()
	userA, userB := uuid.New(), uuid.New()
	tag := uuid.NewString()[:8]
	emailA, emailB := "ada-"+tag+"@example.invalid", "bob-"+tag+"@example.invalid"
	for _, x := range []struct {
		tenantID, userID uuid.UUID
		username, email  string
	}{{tenantA, userA, "ada-" + tag, emailA}, {tenantB, userB, "bob-" + tag, emailB}} {
		if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, x.tenantID, "tenant-"+x.tenantID.String()[:8]); err != nil {
			t.Fatalf("seed tenant: %v", err)
		}
		asTenant(t, pool, x.tenantID,
			`INSERT INTO users (id, tenant_id, username, email) VALUES ($1, $2, $3, $4)`, x.userID, x.tenantID, x.username, x.email)
		asTenant(t, pool, x.tenantID,
			`INSERT INTO user_emails (user_id, email) VALUES ($1, $2)`, x.userID, x.email)
	}
	t.Cleanup(func() {
		for _, id := range []uuid.UUID{tenantA, tenantB} {
			asTenant(t, pool, id, `DELETE FROM users WHERE tenant_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, id)
		}
	})

	ctxA := tenant.WithContext(ctx, &tenant.Context{TenantID: tenantA, IsolationLevel: tenant.IsolationShared})
	ctxB := tenant.WithContext(ctx, &tenant.Context{TenantID: tenantB, IsolationLevel: tenant.IsolationShared})

	// What the statements are up against: on a bare pooled connection the
	// user is not there at all.
	var visible int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = $1`, userA).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("a bare connection sees %d of the user's rows (err %v); row-level security is not in force, the test proves nothing", visible, err)
	}

	// As another tenant the address is not the user's - the tenant's rows
	// are invisible there, so nothing is confirmed and nothing is written.
	if _, err := svc.MarkEmailVerified(ctxB, userA, emailA); !hasCode(err, gerr.ErrInvalidArgument) {
		t.Fatalf("as the other tenant: got %v, want the address refused", err)
	}
	if _, err := svc.MarkEmailVerified(ctxB, userA, ""); !hasCode(err, gerr.ErrNotFound) {
		t.Fatalf("as the other tenant, without an address: got %v, want not found", err)
	}
	// An address that is not the user's proves nothing and is refused.
	if _, err := svc.MarkEmailVerified(ctxA, userA, "someone-else-"+tag+"@example.invalid"); !hasCode(err, gerr.ErrInvalidArgument) {
		t.Fatalf("foreign address: got %v, want invalid argument", err)
	}

	user, err := svc.MarkEmailVerified(ctxA, userA, emailA)
	if err != nil {
		t.Fatalf("mark verified: %v", err)
	}
	if user == nil || user.ID != userA || !user.EmailVerified {
		t.Fatalf("returned user = %+v, want %s with the email verified", user, userA)
	}

	// Both flags are written: the one login reads, and the one on the address.
	var userVerified, addressVerified bool
	if err := inTenant(ctx, pool, tenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT u.email_verified, e.verified_at IS NOT NULL
			FROM users u JOIN user_emails e ON e.user_id = u.id AND lower(e.email) = lower($2)
			WHERE u.id = $1`, userA, emailA).Scan(&userVerified, &addressVerified)
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !userVerified || !addressVerified {
		t.Fatalf("users.email_verified = %v, user_emails.verified_at set = %v, want both", userVerified, addressVerified)
	}

	// The other tenant's user is untouched.
	if err := inTenant(ctx, pool, tenantB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT u.email_verified, e.verified_at IS NOT NULL
			FROM users u JOIN user_emails e ON e.user_id = u.id WHERE u.id = $1`, userB).Scan(&userVerified, &addressVerified)
	}); err != nil {
		t.Fatalf("read back the other user: %v", err)
	}
	if userVerified || addressVerified {
		t.Fatal("the other tenant's user was marked as verified")
	}

	// Without the address the user flag alone is set - an administrator
	// confirming an account by hand.
	if err := inTenant(ctx, pool, tenantB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE users SET email_verified = FALSE WHERE id = $1`, userB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.MarkEmailVerified(ctxB, userB, ""); err != nil {
		t.Fatalf("mark verified without an address: %v", err)
	}
	if err := inTenant(ctx, pool, tenantB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT email_verified FROM users WHERE id = $1`, userB).Scan(&userVerified)
	}); err != nil || !userVerified {
		t.Fatalf("users.email_verified for the second user = %v (err %v), want true", userVerified, err)
	}
}

// --- helpers ---------------------------------------------------------------

// asTenant runs one statement as the application role with the tenant named.
func asTenant(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args ...any) {
	t.Helper()
	err := inTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	})
	if err != nil {
		t.Fatalf("as tenant %s: %v", tenantID, err)
	}
}

func inTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID.String()); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func hasCode(err error, code gerr.ErrorCode) bool {
	ge, ok := gerr.AsGGIDError(err)
	return ok && ge.Code == code
}
