package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#308 R126) regression: pepper rotation must refuse non-admin scope -
// a single swap breaks all password + API-key verification platform-wide.
func TestPepperRotate_NoAdminScope_Forbidden(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password-pepper/rotate", nil)
	w := httptest.NewRecorder()
	h.handlePepperRotate(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 without admin scope, got %d", w.Code)
	}
}

// (#658 R53) mTLS config PUT must be admin-gated like the sibling faces.
func TestMTLSConfig_PutGated(t *testing.T) {
	h := &TrustStoreHandler{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/mtls/config",
		strings.NewReader(`{"require_mtls":false}`))
	w := httptest.NewRecorder()
	h.HandleMTLSConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated mTLS PUT must 403, got %d: %s", w.Code, w.Body.String())
	}
}
