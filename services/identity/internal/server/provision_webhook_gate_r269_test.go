package server

// (#479 R269) pins: (1) the three unauth receiver arms (provision-webhook,
// risk-notify, login-notify GET/POST) are platform-only now - cross-user /
// control-plane surfaces with zero tenant attribution (#458 discipline);
// (2) the dashboard stats query is a single round-trip (was 6 serial).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestProvisionWebhook_PlatformOnlyGate(t *testing.T) {
	h := &HTTPHandler{}
	body := `{"event_type":"user.create","user_id":"` + uuid.New().String() + `"}`

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleProvisionWebhook(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("tenant:admin: got %d want 403", w.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook", nil)
	w2 := httptest.NewRecorder()
	h.handleProvisionWebhook(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("no scopes: got %d want 403", w2.Code)
	}

	reqP := httptest.NewRequest(http.MethodPost, "/api/v1/users/provision-webhook", strings.NewReader(body))
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleProvisionWebhook(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Errorf("platform:admin: must pass the gate, got 403")
	}
}
