package server

// (#R50-backlog, landed R51) Regression: jit provision email must pass
// mail.ParseAddress + a 320-char cap (this path bypassed createUser's HTTP
// validation - arbitrary 1MB strings could be persisted as email/username
// and flowed into ILIKE search). Username capped at 255.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJITProvision_EmailValidation(t *testing.T) {
	h := &HTTPHandler{}
	cases := []struct {
		name string
		body string
	}{
		{"not-an-email", `{"provider":"saml","external_id":"e1","email":"garbage-no-at"}`},
		{"too-long", `{"provider":"saml","external_id":"e1","email":"` + strings.Repeat("a", 321) + "@x.com\"}"},
		{"username-too-long", `{"provider":"saml","external_id":"e1","email":"a@b.com","username":"` + strings.Repeat("u", 256) + `"}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/jit/provision", strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		h.handleJITProvision(context.Background(), w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d want 400", tc.name, w.Code)
		}
	}
}
