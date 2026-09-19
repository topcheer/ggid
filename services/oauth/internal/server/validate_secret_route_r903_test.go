package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#903 R37) route wiring: the documented
// POST /api/v1/oauth/clients/{id}/validate-secret must reach the strength
// handler. The old flat registration (/api/v1/oauth/validate-client-secret,
// the only one) could only ever 400: the handler parses the clients/{id}
// path shape. nil deps are safe here - the subtree gate fires first
// (r330_oauth_agents_tree_regression_test.go precedent).
func TestValidateClientSecret_RouteWired_R903(t *testing.T) {
	h := buildHandler(nil, nil, nil, nil, nil, nil)
	tenant := uuid.New().String()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/web-portal/validate-secret",
		strings.NewReader(`{"secret":"`+strings.Repeat("aB1!", 12)+`"}`))
	req.Header.Set("X-Tenant-ID", tenant)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 via clients/{id}/validate-secret, got %d: %s (#903 R37)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"client_id":"web-portal"`) {
		t.Fatalf("expected client_id echo, got %s (#903 R37)", w.Body.String())
	}

	// Method gate: GET must 405 at the handler, not 404 at the mux.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/clients/web-portal/validate-secret", nil)
	req2.Header.Set("X-Tenant-ID", tenant)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d (#903 R37)", w2.Code)
	}

	// Flat ghost path is gone: 404, never the old always-400.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/validate-client-secret",
		strings.NewReader(`{"secret":"x"}`))
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, req3)
	if w3.Code != http.StatusNotFound {
		t.Fatalf("flat ghost path must 404 after removal, got %d (#903 R37)", w3.Code)
	}
}

// Direct handler: bad client_id shape (embedded slash) stays an honest 400.
func TestValidateClientSecret_BadClientID_R903(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/a/b/validate-secret",
		strings.NewReader(`{"secret":"x"}`))
	w := httptest.NewRecorder()
	handleValidateClientSecret(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid client_id") {
		t.Fatalf("expected 400 invalid client_id, got %d: %s (#903 R37)", w.Code, w.Body.String())
	}
}
