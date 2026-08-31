package server

// (#121 R51) Regression: JIT MFA enroll must never fabricate enrollment
// success - high-risk requests get an honest 501, low-risk keep the
// not_required gate response.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJITMFAEnroll_HonestNotImplemented(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/jit-enroll",
		strings.NewReader(`{"user_id":"u1","risk_score":80}`))
	w := httptest.NewRecorder()
	h.handleJITMFAEnroll(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("high-risk enroll: got %d want 501 (#121)", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Error("response must not leak a fabricated TOTP secret (#121)")
	}
}

func TestJITMFAEnroll_LowRiskStillGated(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/jit-enroll",
		strings.NewReader(`{"user_id":"u1","risk_score":10}`))
	w := httptest.NewRecorder()
	h.handleJITMFAEnroll(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "not_required") {
		t.Errorf("low-risk enroll: got %d %s want 200 not_required", w.Code, w.Body.String())
	}
}
