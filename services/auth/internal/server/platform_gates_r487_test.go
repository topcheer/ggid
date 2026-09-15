package server

// (R487 sa-65/sa-66) pins:
// 1. Pepper rotation/status are platform-level (a swap is a process-global
//    auth kill-switch for every tenant). tenant:admin must get 403 on both
//    arms; platform:admin must pass the gate (proven via the 405 method
//    check that sits behind the gate - executing a real rotation from a
//    test would swap the global pepper).
// 2. The strength estimator caps input length: the endpoint is
//    unauthenticated and estimation cost is linear in password length.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPepperPlatformGate_R487(t *testing.T) {
	h := &Handler{}
	for _, tc := range []struct {
		name, method, path, scopes string
		want                       int
	}{
		{"rotate tenant:admin", http.MethodPost, "/api/v1/auth/password-pepper/rotate", "tenant:admin", http.StatusForbidden},
		{"rotate no scope", http.MethodPost, "/api/v1/auth/password-pepper/rotate", "", http.StatusForbidden},
		{"rotate platform:admin passes gate", http.MethodGet, "/api/v1/auth/password-pepper/rotate", "platform:admin", http.StatusMethodNotAllowed},
		{"status tenant:admin", http.MethodGet, "/api/v1/auth/password-pepper/status", "tenant:admin", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		w := httptest.NewRecorder()
		if strings.Contains(tc.path, "status") {
			h.handlePepperStatus(w, req)
		} else {
			h.handlePepperRotate(w, req)
		}
		if w.Code != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestPasswordStrength_LengthCap_R487(t *testing.T) {
	// Gate (registration path): >256 chars must fail fast without paying
	// the linear-cost estimation.
	if ok, _ := checkPasswordStrengthGate(strings.Repeat("a", 257) + "A1!"); ok {
		t.Error("gate must reject >256-char passwords before estimating")
	}
	if ok, _ := checkPasswordStrengthGate("CorrectHorseBattery9!"); !ok {
		t.Error("gate must still accept a strong normal-length password")
	}
	// Handler (unauthenticated endpoint): >256 chars -> 400, not a
	// multi-millisecond estimate.
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password/strength",
		strings.NewReader(`{"password":"`+strings.Repeat("a", 1024)+`A1!"}`))
	w := httptest.NewRecorder()
	h.handlePasswordStrength(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("strength endpoint: got %d want 400 for oversized password", w.Code)
	}
}
