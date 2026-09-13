package httpserver

// (#596 C1 R32) export format whitelist: 'JSON' uppercase/typos/garbage used
// to silently serve a CSV attachment with 200.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMembersExport_FormatWhitelist(t *testing.T) {
	mux := newTestOrgMux()
	for _, bad := range []string{"JSON", "xml", "junk"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/members/export?format="+bad, nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("format=%s must 400, got %d: %s", bad, rr.Code, rr.Body.String())
		}
	}
}
