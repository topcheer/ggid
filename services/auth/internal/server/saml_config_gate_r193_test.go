package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#387 R193) reading the platform-global SAML trust config must require
// admin scope, mirroring putSAMLConfig. Previously the GET was JWT-only:
// any tenant's Viewer/NoRole user could read the stored blob incl. the IdP
// certificate, while the gateway's router.go comment claimed admin auth.
func TestGetSAMLConfig_RequiresAdminScope(t *testing.T) {
	h := &Handler{}

	// No X-Scopes: must 403 before touching the pool.
	req := httptest.NewRequest(http.MethodGet, "/saml/config", nil)
	w := httptest.NewRecorder()
	h.getSAMLConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("GET /saml/config without admin scope must 403, got %d", w.Code)
	}
}
