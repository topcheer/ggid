package server

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The per-app rule on a real database (docs/design/social-connectors-per-app.md):
// the listing answers, for one app, its own entry when it has one and the
// tenant's otherwise; an entry of the app's that is switched off takes the
// provider off its list; and with no app named the answer is the one the
// previous query gave. Opt-in: set GGID_TEST_DATABASE_URL to a throwaway
// PostgreSQL built from deploy/migrations.

// seedConnectorTenant makes a tenant with two registered apps and returns
// its id; the rows any test adds are removed afterwards.
func seedConnectorTenant(t *testing.T, pool *pgxpool.Pool, ctx context.Context) uuid.UUID {
	t.Helper()
	tenantID := uuid.New()
	tag := "connectors-" + tenantID.String()[:8]
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tenantID, tag); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	// Registered as soon as the tenant exists, so that a failure further on
	// leaves nothing behind. Registered first so that it runs last: the rows
	// go while the pool is open.
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM client_idp_configs WHERE tenant_id = $1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM tenant_idp_configs WHERE tenant_id = $1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM oauth_clients WHERE tenant_id = $1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenantID)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO oauth_clients (tenant_id, client_id, name) VALUES ($1, 'gcid_app', 'app'), ($1, 'gcid_other', 'other')`, tenantID); err != nil {
		t.Fatalf("seed apps: %v", err)
	}
	return tenantID
}

// seedTenantConnector adds the tenant's entry for a provider and answers its id.
func seedTenantConnector(t *testing.T, pool *pgxpool.Pool, ctx context.Context, tenantID uuid.UUID, name, config string, enabled bool) string {
	t.Helper()
	var id string
	err := pool.QueryRow(ctx, `INSERT INTO tenant_idp_configs (tenant_id, name, provider, config_json, enabled)
		VALUES ($1, $2, $2, $3::jsonb, $4) RETURNING id::text`, tenantID, name, config, enabled).Scan(&id)
	if err != nil {
		t.Fatalf("seed the tenant's %s: %v", name, err)
	}
	return id
}

// seedAppConnector adds an app's entry for a provider and answers its id.
func seedAppConnector(t *testing.T, pool *pgxpool.Pool, ctx context.Context, tenantID uuid.UUID, clientID, name, config string, enabled bool) string {
	t.Helper()
	var id string
	err := pool.QueryRow(ctx, `INSERT INTO client_idp_configs (tenant_id, client_id, idp_type, name, config_json, enabled)
		VALUES ($1, $2, 'oidc', $3, $4::jsonb, $5) RETURNING id::text`, tenantID, clientID, name, config, enabled).Scan(&id)
	if err != nil {
		t.Fatalf("seed the app's %s: %v", name, err)
	}
	return id
}

func TestSocialConnectorRows_AppEntries_OnADatabase(t *testing.T) {
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	tenantID := seedConnectorTenant(t, pool, ctx)

	// The tenant's: Apple registers both apps for native sign-in, Google and
	// GitHub are on.
	tenantApple := seedTenantConnector(t, pool, ctx, tenantID, "apple", `{"native_apps": {"gcid_app": "com.tenant.app", "gcid_other": "com.tenant.app"}}`, true)
	tenantGoogle := seedTenantConnector(t, pool, ctx, tenantID, "google", `{"client_id": "tenant-google"}`, true)
	tenantGithub := seedTenantConnector(t, pool, ctx, tenantID, "github", `{}`, true)
	// gcid_app owns Google with its own credentials, and has switched GitHub
	// off for itself. gcid_other owns Apple, without a native registration.
	appGoogle := seedAppConnector(t, pool, ctx, tenantID, "gcid_app", "google", `{"client_id": "app-google"}`, true)
	seedAppConnector(t, pool, ctx, tenantID, "gcid_app", "github", `{}`, false)
	appApple := seedAppConnector(t, pool, ctx, tenantID, "gcid_other", "apple", `{"native_apps": {}}`, true)
	h := &Handler{pool: pool}

	type want = connectorWant
	byKey := func(rows []socialConnectorRow) map[string]socialConnectorRow {
		out := map[string]socialConnectorRow{}
		for _, row := range rows {
			out[row.Slug] = row
		}
		return out
	}
	for name, tc := range map[string]struct {
		client string
		want   map[string]want
	}{
		"the app's own, the tenant's, and the one switched off": {
			"gcid_app",
			map[string]want{
				"google": {appGoogle, socialScopeClient, false},
				"apple":  {tenantApple, socialScopeTenant, true},
			},
		},
		"another app's own": {
			"gcid_other",
			map[string]want{
				"google": {tenantGoogle, socialScopeTenant, false},
				"apple":  {appApple, socialScopeClient, false},
				"github": {tenantGithub, socialScopeTenant, false},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := h.listSocialConnectorRows(ctx, tenantID, tc.client)
			if err != nil {
				t.Fatalf("listSocialConnectorRows: %v", err)
			}
			got := byKey(rows)
			if len(got) != len(tc.want) {
				t.Fatalf("%d rows for %s (%v); want exactly %v", len(rows), tc.client, rows, keysOf(tc.want))
			}
			for slug, w := range tc.want {
				row := got[slug]
				if row.ID != w.id || row.Scope != w.scope || row.Native != w.native {
					t.Errorf("%s for %s = id %s scope %v native %v; want id %s scope %v native %v", slug, tc.client, row.ID, row.Scope, row.Native, w.id, w.scope, w.native)
				}
			}
		})
	}

	// With no app named, the answer is the one the query gave before
	// connectors per app existed, row for row.
	rows, err := h.listSocialConnectorRows(ctx, tenantID, "")
	if err != nil {
		t.Fatalf("listSocialConnectorRows: %v", err)
	}
	before, err := h.pool.Query(ctx, `SELECT DISTINCT ON (lower(name)) id, lower(name),
		        COALESCE(lower(name) = 'apple' AND (config_json -> 'native_apps') ? $3, false)
		   FROM tenant_idp_configs
		  WHERE tenant_id = $1 AND idp_type = 'oidc' AND enabled = true
		    AND lower(name) = ANY($2)
		  ORDER BY lower(name), created_at DESC`,
		tenantID, socialProviderSlugs, "")
	if err != nil {
		t.Fatalf("the previous query: %v", err)
	}
	defer before.Close()
	var previous []socialConnectorRow
	for before.Next() {
		var row socialConnectorRow
		if err := before.Scan(&row.ID, &row.Slug, &row.Native); err != nil {
			t.Fatalf("the previous query: %v", err)
		}
		previous = append(previous, row)
	}
	if len(rows) != len(previous) || len(rows) != 3 {
		t.Fatalf("without an app: %d rows, the previous query gave %d; want the same three", len(rows), len(previous))
	}
	for i := range rows {
		if rows[i] != previous[i] {
			t.Errorf("row %d changed without an app named: %+v; the previous query gave %+v", i, rows[i], previous[i])
		}
	}
}

func TestLoadClientSocialConfig_OnADatabase(t *testing.T) {
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	tenantID := seedConnectorTenant(t, pool, ctx)
	seedTenantConnector(t, pool, ctx, tenantID, "google", `{"client_id": "tenant-google"}`, true)
	seedAppConnector(t, pool, ctx, tenantID, "gcid_app", "google", `{"client_id": "app-google"}`, true)
	seedAppConnector(t, pool, ctx, tenantID, "gcid_app", "github", `{}`, false)
	h := &Handler{pool: pool}

	cfg, found, err := h.loadClientSocialConfig(ctx, tenantID, "gcid_app", "google")
	if err != nil || !found || cfg == nil || cfg.ClientID != "app-google" {
		t.Fatalf("the app's Google: found %v cfg %+v err %v", found, cfg, err)
	}
	// The tenant's entry is not the app's, for the app level.
	if _, found, err := h.loadClientSocialConfig(ctx, tenantID, "gcid_other", "google"); err != nil || found {
		t.Fatalf("another app owns no Google entry: found %v err %v", found, err)
	}
	// An app the tenant has not registered: not found, whatever the tenant has.
	if _, found, err = h.loadClientSocialConfig(ctx, tenantID, "gcid_nobody", "apple"); err != nil || found {
		t.Fatalf("an unregistered app: found %v err %v", found, err)
	}
	// Switched off: found, and nothing to use.
	if cfg, found, err = h.loadClientSocialConfig(ctx, tenantID, "gcid_app", "github"); err != nil || !found || cfg != nil {
		t.Fatalf("switched off: found %v cfg %+v err %v", found, cfg, err)
	}
}

// connectorWant is what a listed row is expected to be.
type connectorWant struct {
	id     string
	scope  socialConfigScope
	native bool
}

func keysOf(m map[string]connectorWant) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
