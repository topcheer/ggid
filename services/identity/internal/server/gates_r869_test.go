package server

// (#869 R68) companion pins: six identity admin-family handlers were
// ungated in-service (the gateway was the only gate; identity listens on
// all interfaces). privilege-creep additionally has NO gateway gate at all.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIdentityGateFamily_Ungated403_R869(t *testing.T) {
	h := &HTTPHandler{}
	cases := []struct {
		name string
		h    func(http.ResponseWriter, *http.Request)
		req  *http.Request
	}{
		{"rls-enable", h.handleRLSEnable, httptest.NewRequest(http.MethodPost, "/api/v1/admin/rls/enable/users", nil)},
		{"rls-status", h.handleRLSStatus, httptest.NewRequest(http.MethodGet, "/api/v1/admin/rls/status", nil)},
		{"rls-test", h.handleRLSTest, httptest.NewRequest(http.MethodPost, "/api/v1/admin/rls/test", nil)},
		{"secrets-list", h.handleSecretsList, httptest.NewRequest(http.MethodGet, "/api/v1/admin/secrets", nil)},
		{"secrets-rotate", h.handleSecretsRotate, httptest.NewRequest(http.MethodPost, "/api/v1/admin/secrets/rotate/foo", nil)},
		{"backup-list", h.handleBackupList, httptest.NewRequest(http.MethodGet, "/api/v1/admin/backups", nil)},
		{"privilege-baseline", h.handlePrivilegeBaseline, httptest.NewRequest(http.MethodPut, "/api/v1/policy/roles/r1/baseline", nil)},
		{"privilege-creep-scan", h.handlePrivilegeCreep, httptest.NewRequest(http.MethodPost, "/api/v1/identity/privilege-creep/scan", nil)},
		{"secrets-health", h.handleSecretsHealth, httptest.NewRequest(http.MethodGet, "/api/v1/admin/secrets/health", nil)},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		tc.h(w, tc.req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: ungated caller must get 403, got %d", tc.name, w.Code)
		}
	}
}

func TestIdentityGateFamily_PlatformVsTenantShape_R869(t *testing.T) {
	h := &HTTPHandler{}
	// /api/v1/admin/* legs mirror the gateway platform-only prefix:
	// tenant:admin must NOT pass, platform:admin must.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/rls/enable/users", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleRLSEnable(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("rls-enable: tenant:admin must not pass the platform gate, got %d", w.Code)
	}

	req.Header.Set("X-Scopes", "platform:admin")
	w = httptest.NewRecorder()
	h.handleRLSEnable(w, req)
	// Past the gate now: table-name validation answers 400 ("users" is valid,
	// so this proceeds to the nil-repo path; any non-403 proves the gate let it through).
	if w.Code == http.StatusForbidden {
		t.Fatalf("rls-enable: platform:admin must pass the gate, got 403")
	}

	// privilege-creep is NOT under /api/v1/admin/: tenant:admin is the gate.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/policy/roles/r1/baseline", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w = httptest.NewRecorder()
	h.handlePrivilegeBaseline(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatalf("privilege-baseline: tenant:admin must pass the admin gate, got 403")
	}
}
