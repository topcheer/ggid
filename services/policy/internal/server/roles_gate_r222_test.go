package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func policyTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	(&HTTPServer{}).RegisterRoutes(mux)
	return mux
}

// (#429 R222) roles CRUD subtree requires admin scope in-service.
func TestRolesCRUD_AdminGate(t *testing.T) {
	mux := policyTestMux(t)
	roleID := uuid.New().String()

	cases := []struct {
		name   string
		method string
		path   string
	}{
		{"createRole", http.MethodPost, "/api/v1/roles"},
		{"roleUpdate", http.MethodPut, "/api/v1/roles/" + roleID},
		{"roleDelete", http.MethodDelete, "/api/v1/roles/" + roleID},
		{"rolePermsGrant", http.MethodPost, "/api/v1/roles/" + roleID + "/permissions"},
		{"rolePermsRevoke", http.MethodDelete, "/api/v1/roles/" + roleID + "/permissions"},
		{"setParent", http.MethodPost, "/api/v1/roles/" + roleID + "/parent"},
		{"bulkAssign", http.MethodPost, "/api/v1/roles/" + roleID + "/bulk-assign"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Tenant-ID", uuid.New().String()) // tenant ok, no admin scope
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s non-admin: got %d want 403 (#429)", tc.name, rr.Code)
		}
	}
}

// (#429 R222) multi-segment risk-score sub-paths are 404, not fake scores.
func TestRiskScores_MultiSegment404(t *testing.T) {
	mux := policyTestMux(t)
	for _, path := range []string{
		"/api/v1/risk/scores/x/y/z",
		"/api/v1/risk/scores/",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Tenant-ID", uuid.New().String())
		// (#762 R497) scores are admin-gated now; 404-vs-parse must be
		// observed past the gate, so supply an admin scope.
		req.Header.Set("X-Scopes", "platform:admin")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s: got %d want 404 (#429)", path, rr.Code)
		}
	}
}
