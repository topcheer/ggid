package server

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The pool-backed anonymousStore against a real PostgreSQL: the row it
// makes carries the marks of an anonymous device user, the second call for
// a device finds that row, and the client check tells a public client from
// the other kinds. Opt-in like the other statement tests: set
// GGID_TEST_DATABASE_URL to a throwaway PostgreSQL built from
// deploy/migrations (086 included).
func TestAnonymousStore_WithDatabase(t *testing.T) {
	url := os.Getenv("GGID_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })

	tenant := uuid.New()
	// The rows are the tenant's own: the connection may be the application
	// role, which row-level security holds to app.tenant_id (as in production).
	t.Cleanup(func() {
		_ = linkingInTenant(ctx, pool, tenant, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from users where tenant_id = $1`, tenant)
			return err
		})
		_ = linkingInTenant(ctx, pool, tenant, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from oauth_clients where tenant_id = $1`, tenant)
			return err
		})
	})

	for _, c := range []struct {
		id, typ string
		enabled bool
	}{
		{"pub-" + tenant.String()[:8], "public", true},
		{"conf-" + tenant.String()[:8], "confidential", true},
		{"off-" + tenant.String()[:8], "public", false},
	} {
		linkingAsTenant(t, pool, tenant,
			`insert into oauth_clients (tenant_id, client_id, name, type, enabled) values ($1, $2, $3, $4, $5)`,
			tenant, c.id, "anonymous test client", c.typ, c.enabled)
	}

	h := &Handler{pool: pool}
	store := poolAnonymousStore{h: h}

	known, err := store.PublicClientExists(ctx, tenant, "pub-"+tenant.String()[:8])
	if err != nil || !known {
		t.Errorf("public client: known=%v err=%v, want known", known, err)
	}
	for _, id := range []string{"conf-" + tenant.String()[:8], "off-" + tenant.String()[:8], "no-such-client", ""} {
		if known, err := store.PublicClientExists(ctx, tenant, id); err != nil || known {
			t.Errorf("client %q: known=%v err=%v, want unknown", id, known, err)
		}
	}

	const device = "db-test-device-0123456789"
	id, created, err := store.FindOrCreateAnonymousUser(ctx, tenant, device)
	if err != nil || !created {
		t.Fatalf("first call: created=%v err=%v, want a new user", created, err)
	}

	var username, email, status, passwordHash string
	var anonymous, emailVerified bool
	var deviceID *string
	// Read as the tenant: under the application role the row is behind the
	// same row-level security the store writes through.
	if err := linkingInTenant(ctx, pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`select username, email, status, password_hash, email_verified, is_anonymous, anonymous_device_id
			 from users where id = $1 and tenant_id = $2`, id, tenant).
			Scan(&username, &email, &status, &passwordHash, &emailVerified, &anonymous, &deviceID)
	}); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if !anonymous || deviceID == nil || *deviceID != device {
		t.Errorf("row marks: is_anonymous=%v anonymous_device_id=%v, want true %q", anonymous, deviceID, device)
	}
	if email != "" || passwordHash != "" || status != "active" || emailVerified {
		t.Errorf("row: email=%q password_hash=%q status=%q email_verified=%v, want no email, no password, active, unverified", email, passwordHash, status, emailVerified)
	}
	if !strings.HasPrefix(username, "anon_") || len(username) != len("anon_")+16 {
		t.Errorf("username %q, want anon_<16 hex>", username)
	}

	// The same device finds the same user; another device gets its own.
	again, created, err := store.FindOrCreateAnonymousUser(ctx, tenant, device)
	if err != nil || created || again != id {
		t.Errorf("second call: id=%s created=%v err=%v, want %s found again", again, created, err, id)
	}
	other, created, err := store.FindOrCreateAnonymousUser(ctx, tenant, "db-test-device-9876543210")
	if err != nil || !created || other == id {
		t.Errorf("another device: id=%s created=%v err=%v, want a new user", other, created, err)
	}
}
