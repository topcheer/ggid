package server

// Gap Regression: consent store wiring (#53 R26 batch 3)
// Validates: /api/v1/oauth/consent/list and /api/v1/oauth/consents/history
// are backed by consent_records (or honest empty results), never fabricated
// demo data, and enforce gateway-injected identity (tenant+user UUID gating).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ = context.Background // used in identity-gating test below

// --- /api/v1/oauth/consents/history (handleConsentsHistory, package-level) ---

func TestConsentsHistory_MethodNotAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/consents/history", nil)
	w := httptest.NewRecorder()
	handleConsentsHistory(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// #53 regression: with no pool and no seeded entries, the API must serve an
// honest empty result, not fabricated demo history (user-001/web-app).
func TestConsentsHistory_EmptyWhenNoPool_NoFabricatedData(t *testing.T) {
	if consentHistoryPool != nil {
		t.Skip("pool already wired by another test")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consents/history", nil)
	req.Header.Set("X-User-ID", uuid.New().String())
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	handleConsentsHistory(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp struct {
		History []consentHistoryEntry `json:"history"`
		Total   int                   `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Total != 0 || len(resp.History) != 0 {
		t.Fatalf("expected empty history, got total=%d entries=%d", resp.Total, len(resp.History))
	}
}

// In-memory fallback (dev/test only): filters and summary must behave.
func TestConsentsHistory_FallbackFiltersAndSummary(t *testing.T) {
	if consentHistoryPool != nil {
		t.Skip("pool already wired by another test")
	}
	saved := consentHistoryStore.entries
	defer func() { consentHistoryStore.entries = saved }()
	consentHistoryStore.entries = []consentHistoryEntry{
		{ID: "h1", ClientID: "web-app", UserID: "u-1", Scopes: []string{"openid"}, Action: "granted", Timestamp: time.Now().UTC().Format(time.RFC3339)},
		{ID: "h2", ClientID: "mobile", UserID: "u-2", Scopes: []string{"profile"}, Action: "revoked", Timestamp: time.Now().UTC().Format(time.RFC3339)},
		{ID: "h3", ClientID: "web-app", UserID: "u-2", Scopes: []string{"email"}, Action: "granted", Timestamp: time.Now().UTC().Format(time.RFC3339)},
	}

	// client filter
	verify := func(query string, wantTotal int, wantAction, wantClient map[string]int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consents/history"+query, nil)
		req.Header.Set("X-User-ID", uuid.New().String())
		req.Header.Set("X-Tenant-ID", uuid.New().String())
		w := httptest.NewRecorder()
		handleConsentsHistory(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("query %q: expected 200, got %d", query, w.Code)
		}
		var resp struct {
			History  []consentHistoryEntry `json:"history"`
			Total    int                   `json:"total"`
			ByAction map[string]int        `json:"by_action"`
			ByClient map[string]int        `json:"by_client"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("query %q unmarshal: %v", query, err)
		}
		if resp.Total != wantTotal || len(resp.History) != wantTotal {
			t.Fatalf("query %q: expected total=%d, got %d/%d", query, wantTotal, resp.Total, len(resp.History))
		}
		for k, v := range wantAction {
			if resp.ByAction[k] != v {
				t.Errorf("query %q: by_action[%s]=%d, want %d", query, k, resp.ByAction[k], v)
			}
		}
		for k, v := range wantClient {
			if resp.ByClient[k] != v {
				t.Errorf("query %q: by_client[%s]=%d, want %d", query, k, resp.ByClient[k], v)
			}
		}
	}
	verify("?client_id=web-app", 2, map[string]int{"granted": 2}, map[string]int{"web-app": 2})
	verify("?user_id=u-2", 2, map[string]int{"revoked": 1, "granted": 1}, map[string]int{"mobile": 1, "web-app": 1})
	verify("?action=revoked", 1, map[string]int{"revoked": 1}, map[string]int{"mobile": 1})
	verify("", 3, map[string]int{"granted": 2, "revoked": 1}, map[string]int{"web-app": 2, "mobile": 1})
}

// Identity contract parity with /consent/list (#53 R27): gateway-injected
// identity required (401), malformed/nil UUIDs rejected (400), store failure
// is a 500 - never a silent 200-with-empty during a DB outage.
func TestConsentsHistory_IdentityContractParity(t *testing.T) {
	if consentHistoryPool != nil {
		t.Skip("pool already wired")
	}
	// Lazy pool pointing at a closed port: construction succeeds without
	// dialing; any Query fails fast (connection refused on loopback).
	p, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Skipf("cannot construct lazy pool: %v", err)
	}
	defer p.Close()
	consentHistoryPool = p
	defer func() { consentHistoryPool = nil }()

	cases := []struct {
		name       string
		user, tn   string
		wantStatus int
	}{
		{"missing both", "", "", http.StatusUnauthorized},
		{"missing tenant", "u-1", "", http.StatusUnauthorized},
		{"invalid user uuid", "not-a-uuid", uuid.New().String(), http.StatusBadRequest},
		{"nil user uuid", uuid.Nil.String(), uuid.New().String(), http.StatusBadRequest},
		{"nil tenant uuid", uuid.New().String(), uuid.Nil.String(), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consents/history", nil)
			if tc.user != "" {
				req.Header.Set("X-User-ID", tc.user)
			}
			if tc.tn != "" {
				req.Header.Set("X-Tenant-ID", tc.tn)
			}
			w := httptest.NewRecorder()
			handleConsentsHistory(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("expected %d, got %d", tc.wantStatus, w.Code)
			}
		})
	}

	// Valid UUIDs but unreachable store: honest 500, not a fake-empty 200.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consents/history", nil)
	req.Header.Set("X-User-ID", uuid.New().String())
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	handleConsentsHistory(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("valid identity + unreachable store: expected 500, got %d", w.Code)
	}
}

// --- /api/v1/oauth/consent/list (closure in buildHandler; nil deps are safe
// because registration only captures closures and this route dereferences
// nothing beyond headers and the pool param) ---

func consentListHandler(t *testing.T) http.Handler {
	t.Helper()
	return buildHandler(nil, nil, nil, nil, nil, nil)
}

func TestConsentList_RequiresIdentity(t *testing.T) {
	h := consentListHandler(t)
	// missing headers -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consent/list", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
	// invalid uuids -> 400
	req = httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consent/list", nil)
	req.Header.Set("X-User-ID", "not-a-uuid")
	req.Header.Set("X-Tenant-ID", "also-not")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestConsentList_NilPoolHonestEmpty(t *testing.T) {
	h := consentListHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consent/list", nil)
	req.Header.Set("X-User-ID", uuid.New().String())
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp struct {
		Consents []map[string]any `json:"consents"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Consents == nil || len(resp.Consents) != 0 {
		t.Fatalf("expected honest empty consents array, got %v", resp.Consents)
	}
}

func TestConsentList_MethodNotAllowed(t *testing.T) {
	h := consentListHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/consent/list", nil)
	req.Header.Set("X-User-ID", uuid.New().String())
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// (#53 R27) SQL-shape pinning: consentHistoryPool/consent-list's pool are
// concrete *pgxpool.Pool (no fake injection), so the routing-critical
// clauses are pinned on the named query consts - the honest equivalent of
// a mirrorPool SQL assertion. Guards refactors from dropping the tenant
// filter (BOLA), the ::text cast (TEXT/uuid no implicit cast), or the bound.
func TestConsentSQL_ShapePinned(t *testing.T) {
	mustContain := func(sql, name string, subs ...string) {
		t.Helper()
		for _, sub := range subs {
			if !strings.Contains(sql, sub) {
				t.Errorf("%s: query must keep %q (got: %s)", name, sub, sql)
			}
		}
	}
	shape := []string{
		"FROM consent_records",
		// tenant scope + legacy pre-fix uuid.Nil rows merged (#53 R27).
		"(tenant_id=$1 OR tenant_id='00000000-0000-0000-0000-000000000000')",
		// user_id is TEXT in consent_records; uuid param needs the cast.
		"user_id=$2::text",
		"ORDER BY granted_at DESC",
		"LIMIT 200",
	}
	mustContain(consentHistorySQL, "consentHistorySQL", shape...)
	mustContain(consentListSQL, "consentListSQL", shape...)
}

// (#775 R501) scopeless DELETE used to answer a bare {"status":"revoked"}
// while silently skipping the token/session cascade — withdrawn scopes
// survived on refresh tokens indefinitely. The scope param now NARROWS the
// cascade; with no pool the response must say so honestly.
func TestConsentRevoke_ScopelessDelete_HonestCascadeShape(t *testing.T) {
	orig := mapRepoVar
	mapRepoVar = newOAuthMapRepo(nil)
	t.Cleanup(func() { mapRepoVar = orig })

	uid, tid := uuid.New().String(), uuid.New().String()
	if err := mapRepoVar.Store(context.Background(), "oauth_consents", "c-775", map[string]any{
		"tenant_id": tid, "user_id": uid, "scopes": []string{"openid", "profile"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/oauth/consent/c-775", nil)
	req.Header.Set("X-User-ID", uid)
	req.Header.Set("X-Tenant-ID", tid)
	w := httptest.NewRecorder()
	handleConsentRevoke(w, req, nil)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Status  string `json:"status"`
		Cascade string `json:"cascade"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Status != "revoked" || resp.Cascade != "skipped_no_pool" {
		t.Fatalf("expected honest skipped_no_pool shape, got status=%q cascade=%q", resp.Status, resp.Cascade)
	}
}

// Cross-tenant ownership fail-closed gate must survive the extraction.
func TestConsentRevoke_CrossTenant_404(t *testing.T) {
	orig := mapRepoVar
	mapRepoVar = newOAuthMapRepo(nil)
	t.Cleanup(func() { mapRepoVar = orig })

	uid, tid := uuid.New().String(), uuid.New().String()
	if err := mapRepoVar.Store(context.Background(), "oauth_consents", "c-775b", map[string]any{
		"tenant_id": tid, "user_id": uid, "scopes": []string{"openid"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/oauth/consent/c-775b", nil)
	req.Header.Set("X-User-ID", uid)
	req.Header.Set("X-Tenant-ID", uuid.New().String()) // different tenant
	w := httptest.NewRecorder()
	handleConsentRevoke(w, req, nil)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 fail-closed, got %d", w.Code)
	}
}
