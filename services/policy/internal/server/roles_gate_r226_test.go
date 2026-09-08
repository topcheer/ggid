package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// (#436 R226) tenant:admin passes the role-mutation admin gate (seeded
// LevelTenant flow) - proven by reaching the next check (tenant header)
// instead of "admin scope required".
func TestRolesCRUD_TenantAdminPassesGate(t *testing.T) {
	mux := http.NewServeMux()
	(&HTTPServer{}).RegisterRoutes(mux)

	// also probe the legacy single-assign gate (sa-71 residual)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/roles/assign", nil)
	req2.Header.Set("X-Scopes", "tenant:admin")
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusForbidden || !containsXTenant(rr2.Body.String()) {
		t.Fatalf("tenant:admin assign: got %d %q - gate must pass to tenant check (#436)", rr2.Code, rr2.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/"+uuid.New().String()+"/parent", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // admin gate OK, no tenant header
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin setParent: got %d want 403 (#436)", rr.Code)
	}
	if b := rr.Body.String(); !containsXTenant(b) {
		t.Fatalf("tenant:admin reached tenant-header check (got body %q) - admin gate must pass for tenant:admin (#436)", b)
	}
}

func containsXTenant(s string) bool {
	for i := 0; i+len("X-Tenant-ID") <= len(s); i++ {
		if s[i:i+len("X-Tenant-ID")] == "X-Tenant-ID" {
			return true
		}
	}
	return false
}
