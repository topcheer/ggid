package httpserver

// (#551 C3/C5 R32) quarantine DurationHours and exceptions ExpiresAt/RiskOverrideLevel
// were accepted with zero bounds/zero parsing - negative durations produced an
// already-past AutoReenableAt (control bypass), verbatim garbage expiry strings
// left a security-control exemption's semantics undefined.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/service"
)

func r32Server() *HTTPServer { return NewHTTPServer(nil, service.NewPolicyService(nil), nil) }

func TestQuarantine_DurationBounds(t *testing.T) {
	for _, body := range []string{
		`{"duration_hours":-1}`, // negative -> already-past re-enable
		`{"duration_hours":9999e3}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/abc/quarantine", strings.NewReader(body))
		r32Server().handlePolicyQuarantine(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("duration %s must 400, got %d", body, w.Code)
		}
	}
	// malformed body: honest 400, not silent default substitution
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/abc/quarantine", strings.NewReader("{bad"))
	r32Server().handlePolicyQuarantine(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body must 400, got %d", w.Code)
	}
}

func TestExceptions_ExpiryAndLevelValidation(t *testing.T) {
	cases := []struct{ name, body string }{
		{"garbage expiry", `{"policy_id":"p","expires_at":"not-a-date"}`},
		{"past expiry", `{"policy_id":"p","expires_at":"1999-01-01T00:00:00Z"}`},
		{"bad level", `{"policy_id":"p","risk_override_level":"ultra"}`},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/exceptions", strings.NewReader(c.body))
		r32Server().handlePolicyExceptions(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s must 400, got %d", c.name, w.Code)
		}
	}
}
