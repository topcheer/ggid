package server

// (#102 R44) Regression: step-up challenges must be bound to the caller -
// InitStepUp was callable unlimited times for ANY user (single-guess
// password/TOTP oracle bypassing login-path lockout).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStepUpChallenge_BoundToCaller(t *testing.T) {
	h := &Handler{}

	victim := "99999999-9999-9999-9999-999999999999"
	body := `{"user_id":"` + victim + `","method":"password"}`

	// No caller header: 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/stepup/challenge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.stepUpChallenge(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no X-User-ID: got %d want 403 (#102)", rr.Code)
	}

	// Caller != target: 403.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/stepup/challenge", strings.NewReader(body))
	req.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	rr = httptest.NewRecorder()
	h.stepUpChallenge(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("caller != target: got %d want 403 (#102)", rr.Code)
	}
}
