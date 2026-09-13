package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// (#523 R304) scope-lifecycle POST requires an admin scope (mirroring
// client_onboarding's first-line canon) and validates the trust metadata:
// two-segment scope shape, risk enum, approver chain sanity. GET stays
// ungated (read-only).
func TestScopeLifecycle_AdminGateAndValidation_R304(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		scopes string
		body   string
		want   int
	}{{
		name: "POST without admin scope", method: http.MethodPost, scopes: "", body: `{}`, want: http.StatusForbidden,
	}, {
		name: "POST with ordinary scope", method: http.MethodPost, scopes: "users:read", body: `{}`, want: http.StatusForbidden,
	}, {
		name: "scope without colon", method: http.MethodPost, scopes: "tenant:admin", body: `{"requested_scope":"usersread"}`, want: http.StatusBadRequest,
	}, {
		name: "scope too long", method: http.MethodPost, scopes: "tenant:admin", body: `{"requested_scope":"` + strings.Repeat("a", 127) + `:read` + `"}`, want: http.StatusBadRequest,
	}, {
		name: "bad risk enum", method: http.MethodPost, scopes: "tenant:admin", body: `{"requested_scope":"users:read","risk_level":"extreme"}`, want: http.StatusBadRequest,
	}, {
		name: "empty approver entry", method: http.MethodPost, scopes: "tenant:admin", body: `{"requested_scope":"users:read","approver_chain":[""]}`, want: http.StatusBadRequest,
	}, {
		name: "valid", method: http.MethodPost, scopes: "tenant:admin", body: `{"requested_scope":"users:read"}`, want: http.StatusCreated,
	}, {
		name: "GET stays ungated (read-only)", method: http.MethodGet, scopes: "", body: ``, want: http.StatusOK,
	}} {
		req := httptest.NewRequest(tc.method, "/api/v1/oauth/scope-lifecycle", strings.NewReader(tc.body))
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		handleScopeLifecycle(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d body=%s (#523 R304)", tc.name, rr.Code, tc.want, rr.Body.String())
		}
	}
}

// (#608 R36) the pg List query carries LIMIT 500 like its siblings
// (review_pg.go, scope_store_pg.go). Nil pool fails closed.
func TestPgScopeLifecycle_ListShapePinned(t *testing.T) {
	// nil pool panics (uncontrolled) - so pin the query SHAPE textually
	// instead: the LIMIT 500 cap is the #608 contract.
	const want = "FROM scope_lifecycle ORDER BY created_at DESC LIMIT 500"
	src, _ := os.ReadFile("scope_lifecycle_pg.go")
	if !strings.Contains(string(src), want) {
		t.Fatalf("List must carry the LIMIT 500 cap (shape: %s)", want)
	}
}
