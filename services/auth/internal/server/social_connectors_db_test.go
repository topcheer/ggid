package server

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The connector listing's query on a real database: the native flag follows
// config_json.native_apps for the one client named, a disabled connector is
// not listed, and a provider the social login does not serve is not either.
// Opt-in: set GGID_TEST_DATABASE_URL to a throwaway PostgreSQL built from
// deploy/migrations.
func TestSocialConnectorRows_OnADatabase(t *testing.T) {
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so that it runs last: the rows go while the pool is open.
	t.Cleanup(pool.Close)
	ctx := context.Background()
	tenantID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tenantID, "listing-"+tenantID.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM tenant_idp_configs WHERE tenant_id = $1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenantID)
	})
	seed := func(name, config string, enabled bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO tenant_idp_configs (tenant_id, name, provider, config_json, enabled)
			VALUES ($1, $2, $2, $3::jsonb, $4)`, tenantID, name, config, enabled); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	seed("apple", `{"client_id": "dev.example.signin", "native_apps": {"gcid_app": "com.example.app"}}`, true)
	seed("google", `{}`, true)
	seed("github", `{"native_apps": {"gcid_app": "com.example.app"}}`, false)
	seed("saml-intranet", `{"native_apps": {"gcid_app": "com.example.app"}}`, true)
	h := &Handler{pool: pool}

	for _, tc := range []struct {
		name, client  string
		apple, google bool
	}{
		{"the registered client", "gcid_app", true, false},
		{"another client", "gcid_other", false, false},
		{"no client named", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := h.listSocialConnectorRows(ctx, tenantID, tc.client)
			if err != nil {
				t.Fatalf("listSocialConnectorRows: %v", err)
			}
			got := map[string]bool{}
			for _, row := range rows {
				got[row.Slug] = row.Native
			}
			if len(rows) != 2 || got["apple"] != tc.apple || got["google"] != tc.google {
				t.Errorf("rows = %+v; want apple %v and google %v, and nothing else", rows, tc.apple, tc.google)
			}
		})
	}
}
