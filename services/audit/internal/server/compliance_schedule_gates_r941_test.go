package httpserver

// (#941 R52) bare-alias escape regression nail: /api/v1/compliance/schedules
// (audit http.go:367) reached handleComplianceScheduleCRUD with NO admin
// gate - the twin /api/v1/audit/ mounts are behind the gateway admin prefix
// but this alias escaped it. Any authenticated tenant member could
// POST schedules with arbitrary recipients and DELETE compliance controls.
// Gate family mirrors #938 (tenantAdminScopeAny).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComplianceSchedule_AdminGate_R941(t *testing.T) {
	s := &HTTPServer{}
	const alias = "/api/v1/compliance/schedules"

	// Leg 1: ordinary tenant member (valid tenant context, ordinary scope)
	// must be 403 on every method - the old contract served 201/200/204.
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(m, alias, strings.NewReader(`{"report_type":"x","frequency":"daily","recipients":["a@b.c"]}`))
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		req.Header.Set("X-Scopes", "users:read")
		s.handleComplianceScheduleCRUD(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s with ordinary scope must 403, got %d body=%s", m, w.Code, w.Body.String())
		}
	}

	// Leg 2: no scopes at all -> 403 (gate is first, fail-closed).
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, alias, nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	s.handleComplianceScheduleCRUD(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope POST must 403, got %d", w.Code)
	}

	// Leg 3: tenant:admin passes the gate and reaches the tenant-context
	// validation - garbage tenant after the admin gate proves the gate is
	// not a skip (403 from the tenant leg, not 4xx from nowhere).
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, alias, nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	s.handleComplianceScheduleCRUD(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("admin + garbage tenant must 403 at the tenant leg, got %d", w.Code)
	}

	// Leg 4: platform:admin + valid tenant + no pool -> serves (200), proving
	// the admin path is intact end-to-end in boot mode.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, alias, nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	s.handleComplianceScheduleCRUD(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("platform admin GET must 200 in no-pool mode, got %d body=%s", w.Code, w.Body.String())
	}
}
