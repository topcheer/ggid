package service

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPGConsentStore_NilPool(t *testing.T) {
	store := NewPGConsentStore(nil)
	ctx := context.Background()
	tenantID := uuid.New()
	userID := uuid.New()

	// Get should return nil (not found) with nil pool.
	rec, err := store.Get(ctx, tenantID, userID, "client-1")
	if err != nil {
		t.Fatalf("nil pool Get should not error: %v", err)
	}
	if rec != nil {
		t.Error("nil pool should return nil record")
	}

	// Save should be no-op with nil pool.
	cr := &ConsentRecord{
		TenantID: tenantID, UserID: userID, ClientID: "client-1",
		Scopes: []string{"read:profile"},
	}
	if err := store.Save(ctx, cr); err != nil {
		t.Errorf("nil pool Save should not error: %v", err)
	}

	// Delete / Withdraw should be no-op with nil pool.
	if err := store.Delete(ctx, tenantID, userID, "client-1"); err != nil {
		t.Errorf("nil pool Delete should not error: %v", err)
	}
	if err := store.Withdraw(ctx, tenantID, userID, "client-1", "read:profile"); err != nil {
		t.Errorf("nil pool Withdraw should not error: %v", err)
	}
}

func TestPGConsentStore_EnsureSchemaNilPool(t *testing.T) {
	store := NewPGConsentStore(nil)
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Errorf("nil pool EnsureSchema should not error: %v", err)
	}
}

// TestConsentStore_NilPoolNeverRemembers pins requirement "nil pool / no store
// configured -> behave exactly as today (always ask)": nothing is ever found.
func TestConsentStore_NilPoolNeverRemembers(t *testing.T) {
	store := NewPGConsentStore(nil)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := store.Save(ctx, &ConsentRecord{TenantID: uuid.New(), UserID: uuid.New(), ClientID: "c", Scopes: []string{"offline_access"}}); err != nil {
			t.Fatalf("save: %v", err)
		}
		rec, err := store.Get(ctx, uuid.Nil, uuid.Nil, "c")
		if err != nil || rec != nil {
			t.Fatalf("nil-pool store must never return a grant: rec=%v err=%v", rec, err)
		}
	}
}

func TestConsentKey(t *testing.T) {
	tenantID := uuid.New()
	userID := uuid.New()
	key := consentKey(tenantID, userID, "client-1")
	if key == "" {
		t.Error("consent key should not be empty")
	}
	// Keys should be unique per client.
	key2 := consentKey(tenantID, userID, "client-2")
	if key == key2 {
		t.Error("keys should differ for different clients")
	}
}

func TestConsentRecord_Fields(t *testing.T) {
	now := time.Now().UTC()
	exp := now.Add(24 * time.Hour)
	cr := &ConsentRecord{
		ID:        uuid.New(),
		TenantID:  uuid.New(),
		UserID:    uuid.New(),
		ClientID:  "test-client",
		Scopes:    []string{"openid", "profile", "email"},
		GrantedAt: now,
		ExpiresAt: &exp, // nullable column: nil means "no expiry"
	}
	if cr.ClientID != "test-client" {
		t.Error("client ID mismatch")
	}
	if len(cr.Scopes) != 3 {
		t.Error("scope count mismatch")
	}
	if cr.ExpiresAt == nil || !cr.ExpiresAt.After(cr.GrantedAt) {
		t.Error("expiry should be set and after grant")
	}
}

// --- pure helpers the authorize handler relies on ---

func TestConsentCoversScopes(t *testing.T) {
	cases := []struct {
		name               string
		granted, requested []string
		want               bool
	}{
		{"exact", []string{"openid", "offline_access"}, []string{"openid", "offline_access"}, true},
		{"subset requested", []string{"openid", "profile", "offline_access"}, []string{"offline_access"}, true},
		{"extra scope requested", []string{"openid", "offline_access"}, []string{"openid", "offline_access", "address"}, false},
		{"scope outside grant", []string{"openid"}, []string{"offline_access"}, false},
		{"case sensitive (RFC 6749 §3.3)", []string{"OpenID"}, []string{"openid"}, false},
		{"no wildcard", []string{"*"}, []string{"offline_access"}, false},
		{"empty request never covered", []string{"openid"}, nil, false},
		{"empty grant", nil, []string{"openid"}, false},
		{"order irrelevant", []string{"email", "openid"}, []string{"openid", "email"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConsentCoversScopes(tc.granted, tc.requested); got != tc.want {
				t.Fatalf("ConsentCoversScopes(%v, %v) = %v, want %v", tc.granted, tc.requested, got, tc.want)
			}
		})
	}
}

// GrantedConsentScopes must mirror what CreateAuthorizationCode actually puts
// on the token: client-registered scopes only, privileged scopes stripped.
func TestGrantedConsentScopes(t *testing.T) {
	client := []string{"openid", "profile", "email", "offline_access"}
	got := GrantedConsentScopes([]string{"openid", "offline_access", "admin", "tenant:admin", "not-registered"}, client)
	if len(got) != 2 || got[0] != "openid" || got[1] != "offline_access" {
		t.Fatalf("granted = %v, want [openid offline_access]", got)
	}

	// Client without configured scopes: every requested (safe) scope is grantable.
	got = GrantedConsentScopes([]string{"openid", "custom:read", "platform:admin"}, nil)
	if len(got) != 2 || got[0] != "openid" || got[1] != "custom:read" {
		t.Fatalf("granted without client scopes = %v", got)
	}

	if got := GrantedConsentScopes([]string{"admin", "tenant:admin"}, client); len(got) != 0 {
		t.Fatalf("privileged-only request must grant nothing, got %v", got)
	}
}

func TestDedupeScopes(t *testing.T) {
	got := dedupeScopes([]string{"openid", "", "offline_access", "openid"})
	if len(got) != 2 || got[0] != "openid" || got[1] != "offline_access" {
		t.Fatalf("dedupeScopes = %v", got)
	}
}

// --- SQL shape pinned against the migration-owned schema ---
//
// The previous store created consent_records WITHOUT a status column and then
// indexed (tenant_id, user_id, client_id, status); its queries read a status
// column that its own DDL never made. These tests pin every statement to the
// canonical columns of deploy/migrations/029_consent_management.sql.

func TestConsentSQL_ShapePinned(t *testing.T) {
	must := func(sql, name string, subs ...string) {
		t.Helper()
		for _, sub := range subs {
			if !strings.Contains(sql, sub) {
				t.Errorf("%s: must keep %q (got: %s)", name, sub, sql)
			}
		}
	}
	mustNot := func(sql, name string, subs ...string) {
		t.Helper()
		for _, sub := range subs {
			if strings.Contains(sql, sub) {
				t.Errorf("%s: must not reference %q (got: %s)", name, sub, sql)
			}
		}
	}

	// Lookup: tenant-scoped, user_id compared as TEXT, only active + unexpired
	// rows, newest first.
	must(consentSelectSQL, "consentSelectSQL",
		"FROM consent_records",
		"tenant_id=$1 AND user_id=$2::text AND client_id=$3",
		"status='active'",
		"(expires_at IS NULL OR expires_at > now())",
		"ORDER BY granted_at DESC",
		"expires_at",
	)
	// A tenant-less legacy grant must never satisfy a tenant-scoped request.
	mustNot(consentSelectSQL, "consentSelectSQL", "00000000-0000-0000-0000-000000000000", "OR tenant_id")

	// Save: writes the canonical NOT NULL columns (purpose, status,
	// policy_version) the migration declares without defaults for purpose.
	must(consentInsertSQL, "consentInsertSQL",
		"INSERT INTO consent_records",
		"(id, tenant_id, user_id, client_id, purpose, scopes, status, policy_version, granted_at, expires_at)",
		"'active'",
	)
	must(consentUpdateSQL, "consentUpdateSQL",
		"UPDATE consent_records",
		"unnest(scopes || $5::text[])", // union, never replace
		"purpose=$4 AND status='active'",
	)

	// Withdrawal flips status and stamps withdrawn_at (the migration's
	// withdrawal columns), never a boolean "withdrawn" flag.
	for name, sql := range map[string]string{
		"consentWithdrawByClientSQL": consentWithdrawByClientSQL,
		"consentWithdrawByKeySQL":    consentWithdrawByKeySQL,
	} {
		must(sql, name, "UPDATE consent_records", "status='withdrawn'", "withdrawn_at=now()", "user_id=$2::text")
		mustNot(sql, name, "withdrawn=", "withdrawn BOOLEAN")
	}
	must(consentNarrowScopeSQL, "consentNarrowScopeSQL", "array_remove(scopes, $4)", "$4 = ANY(scopes)")

	// Columns that exist only in the 029 shape (050 omits them) or that the
	// migration never declares are never referenced by any statement.
	for name, sql := range map[string]string{
		"select":   consentSelectSQL,
		"insert":   consentInsertSQL,
		"update":   consentUpdateSQL,
		"del":      consentWithdrawByClientSQL,
		"narrow":   consentNarrowScopeSQL,
		"withdraw": consentWithdrawByKeySQL,
	} {
		mustNot(sql, name, "created_at", "updated_at", "withdrawn BOOLEAN", "withdrawn=")
	}

	// Startup safety: EnsureSchema probes the catalog first and runs DDL only
	// when the migration-owned table is absent - on a migrated database no
	// CREATE TABLE/INDEX is ever attempted, so no privilege or column
	// mismatch can make startup DDL fail there.
	must(consentSchemaProbeSQL, "consentSchemaProbeSQL", "to_regclass('public.consent_records') IS NOT NULL")
}

// TestConsentSchemaDDL_MatchesMigration parses consentSchemaDDL and the
// canonical migration and asserts (a) identical consent_records column sets
// and (b) every column referenced by a CREATE INDEX exists in the CREATE
// TABLE of the same statement - the exact failure mode of the old store
// (index on a non-existent column) is made structurally impossible.
func TestConsentSchemaDDL_MatchesMigration(t *testing.T) {
	migPath := "../../../../deploy/migrations/029_consent_management.sql"
	mig, err := os.ReadFile(migPath)
	if err != nil {
		t.Skipf("migration not available at %s: %v", migPath, err)
	}

	columns := func(ddl string) []string {
		t.Helper()
		body := regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS consent_records \((.*?)\);`).FindStringSubmatch(ddl)
		if body == nil {
			t.Fatalf("no CREATE TABLE consent_records in DDL:\n%s", ddl)
		}
		var cols []string
		for _, line := range strings.Split(body[1], "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			cols = append(cols, strings.Fields(line)[0])
		}
		sort.Strings(cols)
		return cols
	}

	want := columns(string(mig))
	got := columns(consentSchemaDDL)
	if strings.Join(want, ",") != strings.Join(got, ",") {
		t.Fatalf("consentSchemaDDL columns diverge from migration 029:\n migration: %v\n store:     %v", want, got)
	}

	declared := map[string]bool{}
	for _, c := range got {
		declared[c] = true
	}
	indexes := regexp.MustCompile(`(?s)CREATE INDEX IF NOT EXISTS \w+\s+ON consent_records\(([^)]*)\)`).FindAllStringSubmatch(consentSchemaDDL, -1)
	if len(indexes) < 4 {
		t.Fatalf("expected the migration's consent_records indexes in the DDL, got %d", len(indexes))
	}
	for _, ix := range indexes {
		for _, col := range strings.Split(ix[1], ",") {
			col = strings.TrimSpace(col)
			if !declared[col] {
				t.Errorf("consentSchemaDDL indexes a column the table does not declare: %q", col)
			}
		}
	}
	// The lookup query's predicate columns are all declared too.
	for _, col := range []string{"tenant_id", "user_id", "client_id", "status", "expires_at", "granted_at", "scopes", "purpose"} {
		if !declared[col] {
			t.Errorf("consentSchemaDDL lacks column %q used by the store queries", col)
		}
	}
}
