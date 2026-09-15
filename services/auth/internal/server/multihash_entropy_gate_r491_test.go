package server

// (R491 #745/#746) pins: multihash verify admin gate (mirror of the #402
// rehash twin) and entropy 256-char cap (mirror of #737 strength gate).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMultiHashVerifyAdminGate_R491(t *testing.T) {
	h := &Handler{}

	// Non-admin scope -> 403 before anything else (no body needed).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/multi-hash/verify", nil)
	req.Header.Set("X-Scopes", "users:read")
	rr := httptest.NewRecorder()
	h.handleMultiHashVerify(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("verify without admin scope: got %d want 403 (#745)", rr.Code)
	}

	// Admin scope passes the gate and reaches body decode (nil body -> 400).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/multi-hash/verify", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleMultiHashVerify(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid request body") {
		t.Fatalf("admin verify should reach body decode, got %d %s", rr.Code, rr.Body.String())
	}
}

func TestPasswordEntropy_LengthCap_R491(t *testing.T) {
	h := &Handler{}

	// 257-char password -> 400 before the rune-map scan.
	body := `{"password":"` + strings.Repeat("a", 257) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password-entropy", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.handlePasswordEntropy(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("257-char password: got %d want 400 (#746)", rr.Code)
	}

	// 256-char password passes the cap (reaches entropy math).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/password-entropy",
		strings.NewReader(`{"password":"`+strings.Repeat("ab", 128)+`"}`))
	rr = httptest.NewRecorder()
	h.handlePasswordEntropy(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("256-char password should pass the cap, got %d", rr.Code)
	}
}
