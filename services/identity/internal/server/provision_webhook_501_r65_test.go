package server

// (#53 R65) pins the honest-501 shape of the provision-webhook receiver:
// the handler used to return a fabricated 200 "processed" receipt with zero
// side effects. Legs: platform:admin + valid body -> 501 with no
// "processed" anywhere in the body; malformed body -> 400 (validation
// retained); method gate -> 405; non-platform scope -> 403 (already pinned
// in provision_webhook_gate_r269_test.go, re-asserted here for one-file
// readability of the contract).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestProvisionWebhook_Honest501(t *testing.T) {
	h := &HTTPHandler{}
	body := `{"event_type":"delete","source_idp":"okta","external_id":"` + uuid.New().String() + `"}`

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook", strings.NewReader(body))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleProvisionWebhook(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("valid authorized event must get 501 (not implemented), got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "processed") {
		t.Fatalf("501 body must not fabricate a processed receipt: %s", w.Body.String())
	}
}

func TestProvisionWebhook_ValidationRetained(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook",
		strings.NewReader(`{"event_type":"","external_id":""}`))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleProvisionWebhook(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing event_type/external_id must stay 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestProvisionWebhook_MethodAndGateRetained(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/provision-webhook", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleProvisionWebhook(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET must stay 405, got %d", w.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook",
		strings.NewReader(`{"event_type":"create","external_id":"x"}`))
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleProvisionWebhook(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin must stay 403 (#479 gate), got %d", w2.Code)
	}
}
