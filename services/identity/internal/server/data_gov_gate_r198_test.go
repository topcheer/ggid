package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#R198, #392) data-governance mutations (classification upsert + DSR
// create) are durable pgx writes and now require admin scope, mirroring
// the #113/#390 DLP twin posture; GETs stay any-auth (tenant-gated only).
func TestDataGovernance_MutationsRequireAdminScope(t *testing.T) {
	h := &HTTPHandler{}
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodPost, "/api/v1/identity/data-governance/classifications"},
		{http.MethodPost, "/api/v1/identity/data-governance/dsr"},
		{http.MethodDelete, "/api/v1/identity/data-governance/classifications"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		h.handleDataGovernance(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s without admin scope must 403, got %d", tc.method, tc.path, w.Code)
		}
		// Same request WITH the admin header passes the gate (fails later
		// on tenant context, never on the scope check).
		req2 := httptest.NewRequest(tc.method, tc.path, nil)
		req2.Header.Set("X-Scopes", "platform:admin")
		w2 := httptest.NewRecorder()
		h.handleDataGovernance(w2, req2)
		if w2.Code == http.StatusForbidden {
			t.Errorf("%s %s with admin scope must pass the gate", tc.method, tc.path)
		}
	}

	// GET stays any-auth: without scopes it must NOT 403 (it fails on
	// missing tenant context with 400 instead - proving the gate is
	// mutation-only).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/data-governance/classifications", nil)
	w := httptest.NewRecorder()
	h.handleDataGovernance(w, req)
	if w.Code == http.StatusForbidden {
		t.Error("GET must stay any-auth, got 403")
	}
}
