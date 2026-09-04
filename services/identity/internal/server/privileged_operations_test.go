package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrivilegedOps_NotConfigured(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest("GET", "/api/v1/identity/privileged-operations", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // (#287 R117) ledger is admin-gated now
	w := httptest.NewRecorder()
	h.handlePrivilegedOperations(w, req)
	if w.Code != http.StatusOK && w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 200 or 503, got %d", w.Code)
	}
}

// (#287 R117) regression: the privilege-elevation ledger must refuse any
// non-admin scope (previously any authenticated tenant user could read
// the full operator history).
func TestPrivilegedOps_NoAdminScope_Forbidden(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest("GET", "/api/v1/identity/privileged-operations", nil)
	w := httptest.NewRecorder()
	h.handlePrivilegedOperations(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 without admin scope, got %d", w.Code)
	}
}

func TestPrivilegedOps_WrongMethod(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest("DELETE", "/api/v1/identity/privileged-operations", nil)
	w := httptest.NewRecorder()
	h.handlePrivilegedOperations(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestNilIfEmpty(t *testing.T) {
	if nilIfEmpty("") != nil {
		t.Error("empty string should return nil")
	}
	if nilIfEmpty("x") != "x" {
		t.Error("non-empty should return itself")
	}
}

func TestIntToStr(t *testing.T) {
	if intToStr(0) != "0" {
		t.Error("0")
	}
	if intToStr(100) != "100" {
		t.Error("100")
	}
	if intToStr(42) != "42" {
		t.Error("42")
	}
}
