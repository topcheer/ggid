package idpconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The idp-config store must never persist a provider secret in plaintext and
// must be able to hand the plaintext back to the code that talks to the IdP.
// These tests exercise the sealing helpers and the Postgres store against the
// real migration (deploy/migrations/078_tenant_idp_configs.sql).

func TestMain(m *testing.M) {
	// pkg/crypto caches the key on first use; make sure one exists before any
	// test in this package seals a value. Per-test overrides still work when
	// nothing has touched the cache yet.
	if os.Getenv("GGID_ENCRYPTION_KEY") == "" && os.Getenv("GGID_IDP_SEAL_NOKEY_HELPER") != "1" {
		os.Setenv("GGID_ENCRYPTION_KEY", strings.Repeat("01", 32))
	}
	os.Exit(m.Run())
}

const sampleConfig = `{"client_id":"cid-1","client_secret":"s3cr3t!","scopes":["openid","email"],"issuer":"https://idp.example.com","clock_skew":120}`

func TestSealConfigJSON_RoundTrip(t *testing.T) {
	sealed, err := SealConfigJSON(sampleConfig)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if strings.Contains(sealed, "s3cr3t!") {
		t.Fatalf("sealed config still contains plaintext secret: %s", sealed)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(sealed), &m); err != nil {
		t.Fatalf("sealed config is not JSON: %v", err)
	}
	sealedSecretValue, _ := m["client_secret"].(string)
	if !strings.HasPrefix(sealedSecretValue, sealedPrefix) {
		t.Fatalf("client_secret not sealed: %q", sealedSecretValue)
	}
	if m["client_id"] != "cid-1" || m["issuer"] != "https://idp.example.com" {
		t.Fatalf("non-secret fields must be untouched: %v", m)
	}
	// Numbers must survive verbatim (no float64 drift such as 1e+03).
	if got := fmt.Sprint(m["clock_skew"]); got != "120" {
		t.Fatalf("clock_skew must stay the integer 120, got %q", got)
	}
	if !HasSealedSecrets(sealed) {
		t.Fatal("HasSealedSecrets must report true for a sealed config")
	}
	if HasSealedSecrets(sampleConfig) {
		t.Fatal("HasSealedSecrets must report false for a plaintext config")
	}

	plain, err := UnsealConfigJSON(sealed)
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if !jsonEqual(t, plain, sampleConfig) {
		t.Fatalf("unsealed config differs:\n got %s\nwant %s", plain, sampleConfig)
	}

	// Sealing is idempotent: already-sealed values are left untouched.
	again, err := SealConfigJSON(sealed)
	if err != nil {
		t.Fatalf("re-seal: %v", err)
	}
	if again != sealed {
		t.Fatalf("re-sealing a sealed config must be a no-op\n got %s\nwant %s", again, sealed)
	}
}

func TestSealConfigJSON_AllSecretKeys(t *testing.T) {
	for _, key := range secretKeys {
		in := `{"` + key + `":"pw-` + key + `","x":1}`
		sealed, err := SealConfigJSON(in)
		if err != nil {
			t.Fatalf("%s: seal: %v", key, err)
		}
		if strings.Contains(sealed, "pw-"+key) {
			t.Fatalf("%s: plaintext leaked: %s", key, sealed)
		}
		plain, err := UnsealConfigJSON(sealed)
		if err != nil {
			t.Fatalf("%s: unseal: %v", key, err)
		}
		if !jsonEqual(t, plain, in) {
			t.Fatalf("%s: round-trip mismatch: %s", key, plain)
		}
	}
}

func TestSealConfigJSON_NonObjectPassthrough(t *testing.T) {
	for _, in := range []string{"[]", "not json", `"{\"a\":1}"`} {
		got, err := SealConfigJSON(in)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", in, err)
		}
		if got != in {
			t.Fatalf("%q: non-object input must pass through unchanged, got %q", in, got)
		}
	}
	for _, in := range []string{"", "  "} {
		if got, _ := SealConfigJSON(in); got != "{}" {
			t.Fatalf("empty input %q normalises to {}, got %q", in, got)
		}
	}
}

func TestSealConfigJSON_SeamPropagatesSealError(t *testing.T) {
	boom := errBoom{}
	_, err := sealConfigJSON(sampleConfig, func(string) (string, error) { return "", boom })
	if err == nil || !strings.Contains(err.Error(), "seal client_secret") {
		t.Fatalf("seal error must be wrapped with the key name, got %v", err)
	}
	sealed, _ := SealConfigJSON(sampleConfig)
	_, err = unsealConfigJSON(sealed, func(string) (string, error) { return "", boom })
	if err == nil || !strings.Contains(err.Error(), "unseal client_secret") {
		t.Fatalf("unseal error must be wrapped with the key name, got %v", err)
	}
}

type errBoom struct{}

func (errBoom) Error() string { return "boom" }

// TestSealConfigJSON_NoKeyFailsClosed runs in a subprocess so it sees a
// process where no key has ever been cached and GGID_ENV is not dev/test.
func TestSealConfigJSON_NoKeyFailsClosed(t *testing.T) {
	if os.Getenv("GGID_IDP_SEAL_NOKEY_HELPER") == "1" {
		_, err := SealConfigJSON(sampleConfig)
		if err == nil {
			os.Exit(0)
		}
		os.Exit(3)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestSealConfigJSON_NoKeyFailsClosed", "-test.v")
	env := []string{"GGID_IDP_SEAL_NOKEY_HELPER=1", "GGID_ENV=production", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("sealing without GGID_ENCRYPTION_KEY must fail closed; helper output:\n%s", out)
	}
}

func TestMaskSecrets(t *testing.T) {
	sealed, err := SealConfigJSON(sampleConfig)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	for _, in := range []string{sampleConfig, sealed} {
		masked, names, err := MaskSecrets(in)
		if err != nil {
			t.Fatalf("mask: %v", err)
		}
		if strings.Contains(masked, "s3cr3t!") || strings.Contains(masked, sealedPrefix) {
			t.Fatalf("masked config leaks the secret: %s", masked)
		}
		if len(names) != 1 || names[0] != "client_secret" {
			t.Fatalf("expected [client_secret] as configured secrets, got %v", names)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(masked), &m); err != nil {
			t.Fatalf("masked config is not JSON: %v", err)
		}
		if _, ok := m["client_secret"]; ok {
			t.Fatalf("client_secret must be removed from the masked config: %s", masked)
		}
		if m["client_id"] != "cid-1" {
			t.Fatalf("non-secret fields must be kept: %s", masked)
		}
	}
	// Empty secrets are not reported as configured.
	_, names, err := MaskSecrets(`{"client_secret":"","client_id":"x"}`)
	if err != nil || len(names) != 0 {
		t.Fatalf("empty secret must not count as configured: %v %v", names, err)
	}
	// Invalid JSON passes through unchanged.
	masked, names, err := MaskSecrets("not json")
	if err != nil || masked != "not json" || len(names) != 0 {
		t.Fatalf("invalid JSON must pass through: %q %v %v", masked, names, err)
	}
}

// --- Postgres store (real migration, isolated schema) -----------------------

func TestPGStore_NilPoolFailsClosed(t *testing.T) {
	s := NewPGStore(nil)
	ctx := context.Background()
	id := uuid.New()
	if err := s.Create(ctx, &TenantIdPConfig{}); err != ErrStoreUnavailable {
		t.Fatalf("Create: got %v", err)
	}
	if _, err := s.GetByID(ctx, id); err != ErrStoreUnavailable {
		t.Fatalf("GetByID: got %v", err)
	}
	if _, err := s.ListByTenant(ctx, id); err != ErrStoreUnavailable {
		t.Fatalf("ListByTenant: got %v", err)
	}
	if err := s.Update(ctx, &TenantIdPConfig{}); err != ErrStoreUnavailable {
		t.Fatalf("Update: got %v", err)
	}
	if err := s.Delete(ctx, id); err != ErrStoreUnavailable {
		t.Fatalf("Delete: got %v", err)
	}
}

func TestPGStore_CRUD(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	tenantA, tenantB := uuid.New(), uuid.New()
	mustExec(t, pool, `INSERT INTO tenants (id) VALUES ($1), ($2)`, tenantA, tenantB)
	s := NewPGStore(pool)

	cfg := &TenantIdPConfig{
		TenantID:   tenantA,
		IdPType:    IdPTypeOIDC,
		Name:       "google",
		ConfigJSON: sampleConfig,
		Enabled:    true,
	}
	if err := s.Create(ctx, cfg); err != nil {
		t.Fatalf("create: %v", err)
	}
	if cfg.ID == uuid.Nil {
		t.Fatal("Create must assign an id")
	}

	// At rest: neither the flattened column nor config_json holds plaintext.
	var colSecret string
	mustScan(t, pool.QueryRow(ctx, `SELECT client_secret FROM tenant_idp_configs WHERE id = $1`, cfg.ID), &colSecret)
	if !strings.HasPrefix(colSecret, sealedPrefix) || strings.Contains(colSecret, "s3cr3t!") {
		t.Fatalf("client_secret column not sealed at rest: %q", colSecret)
	}
	var jsonSecret string
	mustScan(t, pool.QueryRow(ctx, `SELECT config_json->>'client_secret' FROM tenant_idp_configs WHERE id = $1`, cfg.ID), &jsonSecret)
	if !strings.HasPrefix(jsonSecret, sealedPrefix) || strings.Contains(jsonSecret, "s3cr3t!") {
		t.Fatalf("config_json.client_secret not sealed at rest: %q", jsonSecret)
	}
	var scopes []string
	mustScan(t, pool.QueryRow(ctx, `SELECT scopes FROM tenant_idp_configs WHERE id = $1`, cfg.ID), &scopes)
	if strings.Join(scopes, ",") != "openid,email" {
		t.Fatalf("scopes not flattened: %v", scopes)
	}

	// Duplicate (tenant, name) is translated to ErrDuplicate.
	if err := s.Create(ctx, &TenantIdPConfig{TenantID: tenantA, IdPType: IdPTypeOIDC, Name: "google", ConfigJSON: sampleConfig}); err != ErrDuplicate {
		t.Fatalf("duplicate name: got %v", err)
	}

	// Read back: sealed on the wire, unseals to the original plaintext.
	got, err := s.GetByID(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !HasSealedSecrets(got.ConfigJSON) {
		t.Fatalf("store returned an unsealed config: %s", got.ConfigJSON)
	}
	plain, err := UnsealConfigJSON(got.ConfigJSON)
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if !jsonEqual(t, plain, sampleConfig) {
		t.Fatalf("stored config differs after unseal: %s", plain)
	}
	if got.TenantID != tenantA || got.IdPType != IdPTypeOIDC || got.Name != "google" || !got.Enabled {
		t.Fatalf("unexpected row: %+v", got)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("timestamps must be set: %+v", got)
	}

	// The sealed value is decryptable with the shared pkg/crypto helper used
	// by the auth-service reader (loadSocialConfig).
	sealedSecret := extractJSONField(t, got.ConfigJSON, "client_secret")
	if pt, err := ggidcrypto.DecryptTOTPSecret(sealedSecret); err != nil || pt != "s3cr3t!" {
		t.Fatalf("sealed secret must unseal via pkg/crypto: %q %v", pt, err)
	}

	// List is tenant-scoped.
	if _, err := s.ListByTenant(ctx, tenantB); err != nil {
		t.Fatalf("list other tenant: %v", err)
	} else if l, _ := s.ListByTenant(ctx, tenantB); len(l) != 0 {
		t.Fatalf("tenant B must see no configs, got %d", len(l))
	}
	second := &TenantIdPConfig{TenantID: tenantA, IdPType: IdPTypeSAML, Name: "okta", ConfigJSON: `{"entity_id":"https://sp.example.com","private_key":"KEY-MATERIAL"}`}
	if err := s.Create(ctx, second); err != nil {
		t.Fatalf("create second: %v", err)
	}
	list, err := s.ListByTenant(ctx, tenantA)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	if list[0].Name != "google" || list[1].Name != "okta" {
		t.Fatalf("list must be ordered by created_at, got %q, %q", list[0].Name, list[1].Name)
	}
	if strings.Contains(list[1].ConfigJSON, "KEY-MATERIAL") {
		t.Fatalf("saml private_key leaked at rest: %s", list[1].ConfigJSON)
	}

	// Update with the sealed value kept (keep-secret sentinel) re-seals nothing
	// and still decrypts to the original secret.
	updated := *got
	updated.Name = "google-workspace"
	updated.Enabled = false
	if err := s.Update(ctx, &updated); err != nil {
		t.Fatalf("update: %v", err)
	}
	after, err := s.GetByID(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("get after update: %v", err)
	}
	if after.Name != "google-workspace" || after.Enabled {
		t.Fatalf("update not applied: %+v", after)
	}
	if pt, _ := ggidcrypto.DecryptTOTPSecret(extractJSONField(t, after.ConfigJSON, "client_secret")); pt != "s3cr3t!" {
		t.Fatalf("kept secret must still unseal to the original, got %q", pt)
	}

	// Update with a new plaintext secret re-seals it.
	after.ConfigJSON = `{"client_id":"cid-1","client_secret":"rotated","scopes":["openid"]}`
	if err := s.Update(ctx, after); err != nil {
		t.Fatalf("update rotated: %v", err)
	}
	rotated, err := s.GetByID(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("get rotated: %v", err)
	}
	if pt, _ := ggidcrypto.DecryptTOTPSecret(extractJSONField(t, rotated.ConfigJSON, "client_secret")); pt != "rotated" {
		t.Fatalf("rotated secret must unseal to the new value, got %q", pt)
	}
	var colRotated string
	mustScan(t, pool.QueryRow(ctx, `SELECT client_secret FROM tenant_idp_configs WHERE id = $1`, cfg.ID), &colRotated)
	if strings.Contains(colRotated, "rotated") {
		t.Fatalf("rotated client_secret column not sealed: %q", colRotated)
	}

	// Update scoped to the wrong tenant does not match the row.
	wrong := *rotated
	wrong.TenantID = tenantB
	if err := s.Update(ctx, &wrong); err != ErrNotFound {
		t.Fatalf("update with wrong tenant: got %v", err)
	}

	// Delete, then everything reads as not found.
	if err := s.Delete(ctx, cfg.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetByID(ctx, cfg.ID); err != ErrNotFound {
		t.Fatalf("get deleted: got %v", err)
	}
	if err := s.Delete(ctx, cfg.ID); err != ErrNotFound {
		t.Fatalf("delete twice: got %v", err)
	}
	if err := s.Update(ctx, after); err != ErrNotFound {
		t.Fatalf("update deleted: got %v", err)
	}
	if _, err := s.GetByID(ctx, uuid.New()); err != ErrNotFound {
		t.Fatalf("get unknown: got %v", err)
	}
}

// --- helpers ---------------------------------------------------------------

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL not set — skipping Postgres store test")
	}
	schema := "idpcfg_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Skipf("cannot parse %s: %v", dsn, err)
	}
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		admin.Close()
		t.Skipf("cannot create test schema (need CREATE on the database): %v", err)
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

	// Minimal parent table for the tenant FK, then the real migration.
	mustExec(t, pool, `CREATE TABLE tenants (id UUID PRIMARY KEY)`)
	mustExec(t, pool, readMigration(t))
	return pool
}

func readMigration(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	// services/identity/internal/idpconfig -> repo root is four levels up.
	path := filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "deploy", "migrations", "078_tenant_idp_configs.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	return string(data)
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func mustScan(t *testing.T, row pgx.Row, dest ...any) {
	t.Helper()
	if err := row.Scan(dest...); err != nil {
		t.Fatalf("scan: %v", err)
	}
}

func extractJSONField(t *testing.T, doc, key string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatalf("bad json %q: %v", doc, err)
	}
	v, _ := m[key].(string)
	return v
}

func jsonEqual(t *testing.T, a, b string) bool {
	t.Helper()
	var ma, mb any
	if err := json.Unmarshal([]byte(a), &ma); err != nil {
		t.Fatalf("bad json %q: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &mb); err != nil {
		t.Fatalf("bad json %q: %v", b, err)
	}
	return reflect.DeepEqual(ma, mb)
}
