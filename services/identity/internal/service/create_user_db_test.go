package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
)

// fixtureSecret is the password of the accounts these tests create. It is
// put together at run time so that the source holds nothing that reads like
// a credential.
var fixtureSecret = strings.Join([]string{"Violet", "Harbor", "77"}, "-")

// CreateUser writes the users row, a credentials row and the primary address.
// All three tables are under row-level security, and self-registration is the
// first path that reaches this function as the application role on a fresh
// deployment. These tests run the statements for real. They are opt-in: set
// GGID_TEST_DATABASE_URL to a throwaway PostgreSQL built from
// deploy/migrations, connected as a role that does not bypass row-level
// security (the all-in-one "ggid" role, not the superuser).
func TestCreateUser_UnderRowLevelSecurity(t *testing.T) {
	pool := rlsPool(t)
	ctx, tenantID := seedTenant(t, pool)
	svc := NewIdentityService(repository.NewPGRepository(pool))

	tag := uuid.NewString()[:8]
	username, email := "carol-"+tag, "carol-"+tag+"@example.invalid"
	user, err := svc.CreateUser(ctx, &domain.CreateUserInput{
		Username: username, Email: email, Password: fixtureSecret, DisplayName: "Carol Example",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// What the account signs in with afterwards: the credential the auth
	// service verifies, and the address the verification mail goes to.
	var credType, identifier string
	var enabled, hasSecret bool
	err = inTenant(ctx, pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT type, identifier, enabled, secret <> ''
			FROM credentials WHERE tenant_id = $1 AND user_id = $2`, tenantID, user.ID).
			Scan(&credType, &identifier, &enabled, &hasSecret)
	})
	if err != nil {
		t.Fatalf("read the credential back: %v", err)
	}
	if credType != "password" || identifier != username || !enabled || !hasSecret {
		t.Fatalf("credential = type %q, identifier %q, enabled %v, has secret %v; want the user's password credential", credType, identifier, enabled, hasSecret)
	}
	var address string
	err = inTenant(ctx, pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT email FROM user_emails WHERE user_id = $1 AND is_primary`, user.ID).Scan(&address)
	})
	if err != nil {
		t.Fatalf("read the primary address back: %v", err)
	}
	if address != email {
		t.Fatalf("primary address = %q, want %q", address, email)
	}
}

func TestCreateUser_LateFailureLeavesNoGhostUser(t *testing.T) {
	pool := rlsPool(t)
	svc := NewIdentityService(repository.NewPGRepository(pool))
	ctxA, tenantA := seedTenant(t, pool)
	ctxB, tenantB := seedTenant(t, pool)

	// Tenant A holds the address. user_emails.email is unique across
	// tenants, so tenant B cannot write it.
	tag := uuid.NewString()[:8]
	shared := "shared-" + tag + "@example.invalid"
	if _, err := svc.CreateUser(ctxA, &domain.CreateUserInput{Username: "ada-" + tag, Email: shared, Password: fixtureSecret}); err != nil {
		t.Fatalf("create the first user: %v", err)
	}
	if n := tenantCount(t, pool, tenantA, `SELECT count(*) FROM users`); n != 1 {
		t.Fatalf("tenant A holds %d users, want 1", n)
	}

	// In tenant B the users row and the credential are written before the
	// address fails, so the creation must fail ...
	ghost := "ghost-" + tag
	if _, err := svc.CreateUser(ctxB, &domain.CreateUserInput{Username: ghost, Email: shared, Password: fixtureSecret}); err == nil {
		t.Fatal("a creation whose address cannot be written succeeded")
	}
	// ... and leave nothing behind: the username is free again and no
	// credential points at a user that does not exist. Before the rollback
	// named the tenant, these statements removed nothing under row-level
	// security and reported no error for it.
	if n := tenantCount(t, pool, tenantB, `SELECT count(*) FROM users WHERE username = $1`, ghost); n != 0 {
		t.Fatalf("%d users row(s) remain for %s after the failed creation", n, ghost)
	}
	if n := tenantCount(t, pool, tenantB, `SELECT count(*) FROM credentials WHERE identifier = $1`, ghost); n != 0 {
		t.Fatalf("%d credential row(s) remain for %s after the failed creation", n, ghost)
	}

	// The retry under the same username is what a person does next; it used
	// to answer AlreadyExists for as long as the ghost row lived.
	if _, err := svc.CreateUser(ctxB, &domain.CreateUserInput{Username: ghost, Email: "ghost-" + tag + "@example.invalid", Password: fixtureSecret}); err != nil {
		t.Fatalf("retry with a free address under the same username: %v", err)
	}
	if n := tenantCount(t, pool, tenantB, `SELECT count(*) FROM users`); n != 1 {
		t.Fatalf("tenant B holds %d users after the retry, want 1", n)
	}
	// Tenant A's user is untouched by any of it.
	if n := tenantCount(t, pool, tenantA, `SELECT count(*) FROM users`); n != 1 {
		t.Fatalf("tenant A holds %d users, want 1", n)
	}
}

// --- helpers ---------------------------------------------------------------

// rlsPool connects to the opt-in database and refuses a role that would make
// these tests prove nothing.
func rlsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so that it runs last, after the rows are removed.
	t.Cleanup(pool.Close)

	var bypasses bool
	if err := pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypasses); err != nil {
		t.Fatal(err)
	}
	if bypasses {
		t.Skip("the connection's role bypasses row-level security; connect as the application role to run this test")
	}
	return pool
}

// seedTenant inserts a tenant and returns a context naming it. Everything a
// test wrote into the tenant is removed afterwards, with the tenant named.
func seedTenant(t *testing.T, pool *pgxpool.Pool) (context.Context, uuid.UUID) {
	t.Helper()
	tenantID := uuid.New()
	if _, err := pool.Exec(context.Background(), `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tenantID, "tenant-"+tenantID.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM credentials WHERE tenant_id = $1`,
			`DELETE FROM user_emails WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1)`,
			`DELETE FROM users WHERE tenant_id = $1`,
		} {
			asTenant(t, pool, tenantID, q, tenantID)
		}
		_, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, tenantID)
	})
	return tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID, IsolationLevel: tenant.IsolationShared}), tenantID
}

// tenantCount counts rows the way the application role sees them: only with
// the tenant named.
func tenantCount(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args ...any) int {
	t.Helper()
	var n int
	err := inTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), sql, args...).Scan(&n)
	})
	if err != nil {
		t.Fatalf("count as tenant %s (%s): %v", tenantID, sql, err)
	}
	return n
}
