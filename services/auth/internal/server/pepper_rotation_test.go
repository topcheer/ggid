package server

import (
	"net/http"
	"net/http/httptest"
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
