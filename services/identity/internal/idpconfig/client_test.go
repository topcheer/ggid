package idpconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The connectors an app owns: one entry per provider per app, the name is the
// provider's slug in lower case, only a social provider (oidc) is accepted,
// and every read or change by id is bound to the row's tenant.

var (
	clientTenantA = uuid.MustParse("10000000-0000-0000-0000-00000000000a")
	clientTenantB = uuid.MustParse("10000000-0000-0000-0000-00000000000b")
)

func tenantCtx(id uuid.UUID) context.Context {
	return ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: id})
}

func TestClientService_CreateNormalizesTheName(t *testing.T) {
	svc := NewClientService(NewClientMemoryStore())
	ctx := tenantCtx(clientTenantA)
	cfg, err := svc.Create(ctx, clientTenantA, "gcid_app", IdPTypeOIDC, "  Google ", `{"client_id":"cid","client_secret":"s3cr3t!"}`)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if cfg.Name != "google" || cfg.ClientID != "gcid_app" || cfg.TenantID != clientTenantA || !cfg.Enabled || cfg.ID == uuid.Nil {
		t.Fatalf("unexpected row: %+v", cfg)
	}
	// The same provider in another spelling is the same entry.
	if _, err := svc.Create(ctx, clientTenantA, "gcid_app", IdPTypeOIDC, "GOOGLE", `{}`); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a second entry for the provider must be ErrDuplicate, got %v", err)
	}
	// Another app of the tenant may have its own.
	if _, err := svc.Create(ctx, clientTenantA, "gcid_other", IdPTypeOIDC, "google", `{}`); err != nil {
		t.Fatalf("another app's entry: %v", err)
	}
	// And another tenant's app is a different app.
	if _, err := svc.Create(tenantCtx(clientTenantB), clientTenantB, "gcid_app", IdPTypeOIDC, "google", `{}`); err != nil {
		t.Fatalf("another tenant's entry: %v", err)
	}
	list, err := svc.List(ctx, clientTenantA, "gcid_app")
	if err != nil || len(list) != 1 || list[0].Name != "google" {
		t.Fatalf("list of the app: %v %v", err, list)
	}
}

func TestClientService_RefusesWhatItCannotServe(t *testing.T) {
	svc := NewClientService(NewClientMemoryStore())
	ctx := tenantCtx(clientTenantA)
	for name, tc := range map[string]struct {
		tenant  uuid.UUID
		client  string
		idpType IdPType
		name    string
	}{
		"no tenant":           {uuid.Nil, "gcid_app", IdPTypeOIDC, "google"},
		"no client":           {clientTenantA, "  ", IdPTypeOIDC, "google"},
		"client with a space": {clientTenantA, "gcid app", IdPTypeOIDC, "google"},
		"client too long":     {clientTenantA, strings.Repeat("x", 65), IdPTypeOIDC, "google"},
		"saml":                {clientTenantA, "gcid_app", IdPTypeSAML, "corp"},
		"ldap":                {clientTenantA, "gcid_app", IdPTypeLDAP, "corp"},
		"no name":             {clientTenantA, "gcid_app", IdPTypeOIDC, " "},
		"name with a space":   {clientTenantA, "gcid_app", IdPTypeOIDC, "my provider"},
		"name with a slash":   {clientTenantA, "gcid_app", IdPTypeOIDC, "a/b"},
		"name too long":       {clientTenantA, "gcid_app", IdPTypeOIDC, strings.Repeat("a", 101)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.Create(ctx, tc.tenant, tc.client, tc.idpType, tc.name, `{}`); !errors.Is(err, ErrValidation) {
				t.Fatalf("want ErrValidation, got %v", err)
			}
		})
	}
	if list, _ := svc.List(ctx, clientTenantA, "gcid_app"); len(list) != 0 {
		t.Fatalf("a refused request must leave nothing behind: %v", list)
	}
}

func TestClientService_IsBoundToTheRowTenant(t *testing.T) {
	store := NewClientMemoryStore()
	svc := NewClientService(store)
	cfg, err := svc.Create(tenantCtx(clientTenantA), clientTenantA, "gcid_app", IdPTypeOIDC, "apple", `{"client_id":"services.id"}`)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Another tenant's administrator: the entry does not exist for them.
	if _, err := svc.Get(tenantCtx(clientTenantB), cfg.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("get from another tenant: want ErrForbidden, got %v", err)
	}
	if _, err := svc.Update(tenantCtx(clientTenantB), cfg.ID, "apple", `{}`, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("update from another tenant: want ErrForbidden, got %v", err)
	}
	if err := svc.Delete(tenantCtx(clientTenantB), cfg.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("delete from another tenant: want ErrForbidden, got %v", err)
	}
	// No tenant context at all: refused, not skipped.
	if _, err := svc.Get(context.Background(), cfg.ID); !errors.Is(err, ErrTenantContext) {
		t.Fatalf("get without a tenant: want ErrTenantContext, got %v", err)
	}
	still, err := store.GetByID(context.Background(), cfg.ID)
	if err != nil || !still.Enabled || still.TenantID != clientTenantA || still.ConfigJSON != `{"client_id":"services.id"}` {
		t.Fatalf("the entry must be untouched: %v %+v", err, still)
	}

	// Its own tenant reads, switches off, renames and deletes it.
	if _, err := svc.Get(tenantCtx(clientTenantA), cfg.ID); err != nil {
		t.Fatalf("get: %v", err)
	}
	updated, err := svc.Update(tenantCtx(clientTenantA), cfg.ID, "apple", "", false)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Enabled || updated.ConfigJSON != "" {
		t.Fatalf("update not applied: %+v", updated)
	}
	// A rename onto a provider the app already has is refused.
	if _, err := svc.Create(tenantCtx(clientTenantA), clientTenantA, "gcid_app", IdPTypeOIDC, "google", `{}`); err != nil {
		t.Fatalf("second entry: %v", err)
	}
	if _, err := svc.Update(tenantCtx(clientTenantA), cfg.ID, "Google", `{}`, true); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("rename onto an existing provider: want ErrDuplicate, got %v", err)
	}
	if err := svc.Delete(tenantCtx(clientTenantA), cfg.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := svc.Get(tenantCtx(clientTenantA), cfg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after the delete: want ErrNotFound, got %v", err)
	}
	if err := svc.Delete(tenantCtx(clientTenantA), cfg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice: want ErrNotFound, got %v", err)
	}
}

func TestClientPGStore_NilPoolFailsClosed(t *testing.T) {
	s := NewClientPGStore(nil)
	ctx := context.Background()
	id := uuid.New()
	c := &ClientIdPConfig{}
	if err := s.Create(ctx, c); err != ErrStoreUnavailable {
		t.Fatalf("Create: got %v", err)
	}
	if _, err := s.GetByID(ctx, id); err != ErrStoreUnavailable {
		t.Fatalf("GetByID: got %v", err)
	}
	if _, err := s.ListByClient(ctx, clientTenantA, "gcid_app"); err != ErrStoreUnavailable {
		t.Fatalf("ListByClient: got %v", err)
	}
	if err := s.Update(ctx, c); err != ErrStoreUnavailable {
		t.Fatalf("Update: got %v", err)
	}
	if err := s.Delete(ctx, id); err != ErrStoreUnavailable {
		t.Fatalf("Delete: got %v", err)
	}
}

// TestClientPGStore_OnADatabase runs the store against the real migration
// (085) in a schema of its own: secrets are sealed at rest, the database
// refuses an entry for an app that does not exist in the tenant, takes the
// entries with a deleted app, and an update never moves an entry to another
// app. Opt-in: set GGID_TEST_DATABASE_URL to a throwaway PostgreSQL.
func TestClientPGStore_OnADatabase(t *testing.T) {
	pool := newClientStorePool(t)
	ctx := context.Background()
	s := NewClientPGStore(pool)
	seedClient(t, pool, clientTenantA, "gcid_app")
	seedClient(t, pool, clientTenantA, "gcid_other")
	seedClient(t, pool, clientTenantB, "gcid_app")

	// An app's id is unique across tenants in production (oauth_clients'
	// client_id key); this schema does not enforce that, which lets the test
	// prove the store itself keeps an entry with its row's tenant.
	// The service creates an entry switched on; the store stores what it is given.
	cfg := &ClientIdPConfig{TenantID: clientTenantA, ClientID: "gcid_app", IdPType: IdPTypeOIDC, Name: "apple", ConfigJSON: sampleConfig, Enabled: true}
	if err := s.Create(ctx, cfg); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := s.GetByID(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !HasSealedSecrets(got.ConfigJSON) || strings.Contains(got.ConfigJSON, "s3cr3t!") {
		t.Fatalf("the store must seal the secret: %s", got.ConfigJSON)
	}
	plain, err := UnsealConfigJSON(got.ConfigJSON)
	if err != nil || !jsonEqual(t, plain, sampleConfig) {
		t.Fatalf("unsealed config differs: %v %s", err, plain)
	}
	if got.ClientID != "gcid_app" || got.TenantID != clientTenantA || got.Name != "apple" || !got.Enabled {
		t.Fatalf("unexpected row: %+v", got)
	}

	// An app that does not exist in the tenant: refused by the database.
	other := &ClientIdPConfig{TenantID: clientTenantA, ClientID: "gcid_nobody", IdPType: IdPTypeOIDC, Name: "google", ConfigJSON: `{}`}
	if err := s.Create(ctx, other); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("unknown app: want ErrClientNotFound, got %v", err)
	}
	// The same provider twice for one app.
	dup := &ClientIdPConfig{TenantID: clientTenantA, ClientID: "gcid_app", IdPType: IdPTypeOIDC, Name: "apple", ConfigJSON: `{}`}
	if err := s.Create(ctx, dup); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second entry: want ErrDuplicate, got %v", err)
	}

	// Lists are per app.
	for _, tc := range []struct {
		tenant uuid.UUID
		client string
		want   int
	}{{clientTenantA, "gcid_app", 1}, {clientTenantA, "gcid_other", 0}, {clientTenantB, "gcid_app", 0}, {clientTenantA, "gcid_nobody", 0}} {
		list, err := s.ListByClient(ctx, tc.tenant, tc.client)
		if err != nil || len(list) != tc.want {
			t.Fatalf("list %s/%s: %v, want %d rows, got %v", tc.tenant, tc.client, err, tc.want, list)
		}
	}

	// An update cannot move the entry to another app.
	moved := *got
	moved.ClientID = "gcid_other"
	if err := s.Update(ctx, &moved); !errors.Is(err, ErrNotFound) {
		t.Fatalf("moving an entry to another app: want ErrNotFound, got %v", err)
	}
	// A real update keeps a sealed secret as it is.
	got.Enabled = false
	if err := s.Update(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}
	after, err := s.GetByID(ctx, cfg.ID)
	if err != nil || after.Enabled {
		t.Fatalf("after the update: %v %+v", err, after)
	}

	// Deleting the app takes its entries (ON DELETE CASCADE).
	mustExec(t, pool, `DELETE FROM oauth_clients WHERE tenant_id = $1 AND client_id = 'gcid_app'`, clientTenantA)
	if _, err := s.GetByID(ctx, cfg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after the app is deleted: want ErrNotFound, got %v", err)
	}
}

// newClientStorePool opens the test database in a schema of its own with the
// two parent tables the migration refers to, then applies the real migration.
func newClientStorePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL not set; skipping the Postgres store test")
	}
	schema := "clientidpcfg_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Skipf("cannot parse the test database url: %v", err)
	}
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		admin.Close()
		t.Skipf("cannot create the test schema (need CREATE on the database): %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET search_path TO `+schema)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	mustExec(t, pool, `CREATE TABLE tenants (id UUID PRIMARY KEY)`)
	mustExec(t, pool, `CREATE TABLE oauth_clients (
		tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
		client_id VARCHAR(64) NOT NULL,
		UNIQUE (tenant_id, client_id))`)
	mustExec(t, pool, readClientMigration(t))
	return pool
}

func seedClient(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, clientID string) {
	t.Helper()
	mustExec(t, pool, `INSERT INTO tenants (id) VALUES ($1) ON CONFLICT DO NOTHING`, tenantID)
	mustExec(t, pool, `INSERT INTO oauth_clients (tenant_id, client_id) VALUES ($1, $2)`, tenantID, clientID)
}

func readClientMigration(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	// services/identity/internal/idpconfig -> repo root is four levels up.
	path := filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "deploy", "migrations", "085_client_idp_configs.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	return string(data)
}
