package server

// (#646 R50) POST /version is a persistent mutation: admin gate + uuid
// shape, mirroring the rate-limits twin (#639).

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientVersioning_POSTGatedAndUUIDEnforced(t *testing.T) {
	// non-uuid id: 400 before any gate.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/not-a-uuid/version",
		bytes.NewReader([]byte(`{"config":{},"note":"n"}`)))
	w := httptest.NewRecorder()
	handleClientVersioning(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("non-uuid client must 400, got %d: %s", w.Code, w.Body.String())
	}
	// valid uuid without admin scope: 403.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/11111111-1111-1111-1111-111111111113/version",
		bytes.NewReader([]byte(`{"config":{},"note":"n"}`)))
	w = httptest.NewRecorder()
	handleClientVersioning(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated POST must 403, got %d: %s", w.Code, w.Body.String())
	}
	// GET versions list stays open (read-only, static store nil path).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/oauth/clients/11111111-1111-1111-1111-111111111113/versions", nil)
	w = httptest.NewRecorder()
	handleClientVersioning(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET versions must stay 200, got %d", w.Code)
	}
}
