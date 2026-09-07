package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#53 R190, 2da1394fe) mfaWebAuthnFinish used to be a placebo: it returned
// 200 "mfa_webauthn_enrolled" without reading the body or storing anything.
// It now delegates to the real registration finish; with no WebAuthn
// handler wired that path must 503 - never a fake success.
func TestMFAWebAuthnFinish_NotAPlacebo(t *testing.T) {
	h := &Handler{}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/webauthn/finish",
		strings.NewReader(`{"user_id":"u-1"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.mfaWebAuthnFinish(w, req)

	if w.Code == http.StatusOK {
		t.Fatalf("unwired WebAuthn must not return 200 (placebo), got: %s", w.Body.String())
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 honest failure, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "mfa_webauthn_enrolled") {
		t.Fatalf("fabricated enrollment shape must be gone, got: %s", w.Body.String())
	}
}
