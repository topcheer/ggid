package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#309 R126) regression: the conditional-access policy CRUD and the CAE
// control surface (trigger CRUD + manual run) must refuse non-admin scope.
func TestCAPolicies_WriteNoAdminScope_Forbidden(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/conditional-access/policies", nil)
	w := httptest.NewRecorder()
	h.handleConditionalAccess(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("CAP POST: expected 403 without admin scope, got %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/auth/conditional-access/policies/x", nil)
	w = httptest.NewRecorder()
	h.handleConditionalAccess(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("CAP DELETE: expected 403 without admin scope, got %d", w.Code)
	}
}

func TestCAE_WriteNoAdminScope_Forbidden(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cae/run", nil)
	w := httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("CAE run: expected 403 without admin scope, got %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodPut, "/api/v1/auth/cae/triggers", nil)
	w = httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("CAE triggers: expected 403 without admin scope, got %d", w.Code)
	}
}
