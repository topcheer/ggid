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
