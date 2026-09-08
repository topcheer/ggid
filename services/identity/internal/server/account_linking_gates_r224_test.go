package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#434 R224) the process-global account-linking singleton requires
// platform:admin (policy isAdminRequest semantics for globals), and the GET
// arm is no longer open to every relay-authenticated user.
func TestAccountLinkingConfig_GateArms(t *testing.T) {
	h := &HTTPHandler{}
	body := []byte(`{"max_linked_accounts":3}`)

	// PUT with tenant:admin only (previously accepted - the asymmetry).
	req := httptest.NewRequest(http.MethodPut, "/api/v1/account-linking/config", bytes.NewBuffer(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin PUT global config: got %d want 403 (#434)", w.Code)
	}

	// PUT with platform:admin passes.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/account-linking/config", bytes.NewBuffer(body))
	req.Header.Set("X-Scopes", "platform:admin")
	w = httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("platform:admin PUT global config: got %d want 200 (#434)", w.Code)
	}

	// GET without admin scope: previously open, now 403.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/account-linking/config", nil)
	w = httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated GET global config: got %d want 403 (#434)", w.Code)
	}
}
