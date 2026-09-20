package httpserver

// (#766 R499) compliance-schedules CRUD had zero tenant scoping: the list
// returned the global table and DELETE hit any tenant's row. Pins the
// fail-closed gate (mirror of the r39 schedule_collect test family).

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestComplianceScheduleCRUD_TenantGated(t *testing.T) {
	s := &HTTPServer{}
	// no admin scope AND no tenant -> 403 on every method (fail-closed;
	// #941 R52 admin gate fires first, mirror #84 R38/#938 canon)
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		w := httptest.NewRecorder()
		s.handleComplianceScheduleCRUD(w, httptest.NewRequest(m, "/api/v1/audit/compliance-schedules", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s without admin scope must 403, got %d", m, w.Code)
		}
	}
	// malformed tenant -> 403, not a fallthrough (admin scope present so
	// the 403 comes from the tenant leg - proves the gate is no skip)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance-schedules", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	s.handleComplianceScheduleCRUD(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("garbage tenant must 403, got %d", w.Code)
	}
	// valid tenant, no pool -> in-memory boot mode still serves
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance-schedules", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	s.handleComplianceScheduleCRUD(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid tenant GET (no-pool mode) must 200, got %d", w.Code)
	}
}
