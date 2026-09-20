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

// (#940 R52) the scope-lifecycle PG adapter family was removed as dead code
// (assigned in server.go but never read; real persistence flows through the
// service layer and mapRepoVar). The old pin asserted the dead List query's
// LIMIT 500 shape - replaced by a tombstone nail: the dead adapter files
// must stay deleted, and the #608 concern (unbounded List) only ever
// applied to that unreachable code.
func TestPgScopeLifecycle_AdapterFamilyStaysDeleted(t *testing.T) {
	for _, gone := range []string{
		"par_pg.go", "dpop_pg.go", "delegation_pg.go",
		"review_pg.go", "scope_store_pg.go", "scope_lifecycle_pg.go",
	} {
		if _, err := os.Stat(gone); err == nil {
			t.Fatalf("%s resurrected: the #940 dead-adapter removal must stand (re-wire it through mapRepoVar/service layer with real callers instead)", gone)
		}
	}
}
