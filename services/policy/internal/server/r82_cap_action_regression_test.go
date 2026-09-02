package httpserver

// (#210 R82) regressions: conditional-access action enum must be allowlisted
// at write time and fail closed at evaluation - a typo'd action previously
// persisted verbatim and silently downgraded to "allow" in the oauth
// password-grant enforcement, skipping require_mfa step-up and block/deny.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func capPost(t *testing.T, action string) *httptest.ResponseRecorder {
	t.Helper()
	s := &HTTPServer{} // nil policyMap: gate must fire BEFORE any store use
	body := `{"name":"p1","action":"` + action + `","tenant_id":"` + uuid.New().String() + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/conditional-access", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	s.handleConditionalAccess(w, req)
	return w
}

func TestCAPPost_ActionAllowlist(t *testing.T) {
	for _, bad := range []string{"Block", "requrie_mfa", "block_access", "require-mfa", "ALLOW"} {
		if w := capPost(t, bad); w.Code != http.StatusBadRequest {
			t.Errorf("#210 POST action %q: got %d, want 400", bad, w.Code)
		}
	}
	for _, good := range []string{"block", "deny", "require_mfa", "allow"} {
		if w := capPost(t, good); w.Code == http.StatusBadRequest {
			t.Errorf("#210 POST action %q: got 400, want the gate to pass", good)
		}
	}
	// actions-map form carries the same gate (enforcement reads actions.action).
	s := &HTTPServer{}
	body := `{"name":"p1","actions":{"action":"typo"},"tenant_id":"` + uuid.New().String() + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/conditional-access", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	s.handleConditionalAccess(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("#210 POST actions.action typo: got %d, want 400", w.Code)
	}
}

func TestCAPPut_ActionAllowlist(t *testing.T) {
	s := &HTTPServer{}
	id := uuid.New().String()
	for _, bad := range []string{"Block", "requrie_mfa", ""} {
		body := `{"name":"p1","actions":{"action":"` + bad + `"}}`
		req := httptest.NewRequest(http.MethodPut, "/api/v1/policies/conditional-access/"+id, strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", uuid.New().String())
		w := httptest.NewRecorder()
		s.handleConditionalAccess(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("#210 PUT actions.action %q: got %d, want 400", bad, w.Code)
		}
	}
}
