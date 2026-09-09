package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#388 R193) VC mint/list/revoke are platform signing + integrity
// primitives: admin-only, mirroring the sdjwt family pattern.
func TestVCHandlers_RequireAdminScope(t *testing.T) {
	h := &HTTPHandler{}
	cases := []struct {
		name string
		call func()
	}{
		{"issue", func() {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/vc", nil)
			w := httptest.NewRecorder()
			h.handleVCIssue(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("issue without admin scope must 403, got %d", w.Code)
			}
		}},
		{"list", func() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/vc", nil)
			w := httptest.NewRecorder()
			h.handleVCList(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("list without admin scope must 403, got %d", w.Code)
			}
		}},
		{"revoke", func() {
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/vc/vc-1", nil)
			w := httptest.NewRecorder()
			h.handleVCRevoke(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("revoke without admin scope must 403, got %d", w.Code)
			}
		}},
	}
	for _, c := range cases {
		c.call()
	}
}

// (#R193 ledger V3) ungated process-global config writes are admin-only now,
// so a future linking-engine consumer inherits the gate.
func TestConfigPUTs_RequireAdminScope(t *testing.T) {
	h := &HTTPHandler{}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/account-linking/config", nil)
	w := httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("account-linking PUT without admin scope must 403, got %d", w.Code)
	}

	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/identity/import-validation/config", nil)
	w2 := httptest.NewRecorder()
	h.handleImportValidationConfig(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("import-validation PUT without admin scope must 403, got %d", w2.Code)
	}
}

// (#458 R247) the VC store is zero-attribution (issuer-keyed in-mem map):
// list/revoke are platform-only now - tenant:admin must NOT enumerate or
// revoke another tenant's credentials.
func TestVCHandlers_PlatformOnly(t *testing.T) {
	h := &HTTPHandler{}
	for _, tc := range []struct {
		name   string
		scopes string
		want   int
	}{
		{"tenant:admin list", "tenant:admin", http.StatusForbidden},
		{"tenant:admin revoke", "tenant:admin", http.StatusForbidden},
	} {
		_ = tc // matrix rows below
	}
	// list: tenant:admin 403, platform:admin passes (nil engine guarded)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/vc?issuer=did:example:x", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleVCList(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("list tenant:admin: got %d want 403", w.Code)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/identity/vc?issuer=did:example:x", nil)
	req2.Header.Set("X-Scopes", "platform:admin")
	w2 := httptest.NewRecorder()
	h.handleVCList(w2, req2)
	if w2.Code == http.StatusForbidden {
		t.Error("list platform:admin must pass the gate")
	}
	// revoke: same matrix
	req3 := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/vc/urn:vc:ggid:1", nil)
	req3.Header.Set("X-Scopes", "tenant:admin")
	w3 := httptest.NewRecorder()
	h.handleVCRevoke(w3, req3)
	if w3.Code != http.StatusForbidden {
		t.Errorf("revoke tenant:admin: got %d want 403", w3.Code)
	}
	req4 := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/vc/urn:vc:ggid:1", nil)
	req4.Header.Set("X-Scopes", "platform:admin")
	w4 := httptest.NewRecorder()
	h.handleVCRevoke(w4, req4)
	if w4.Code == http.StatusForbidden {
		t.Error("revoke platform:admin must pass the gate")
	}
}
