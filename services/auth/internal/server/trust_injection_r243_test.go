package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#455 R243) the rememberDevice POST must take the user from VERIFIED
// claims (not body/header) and must reject non-hex / oversized fingerprints
// before anything reaches the Redis key namespace.
func TestRememberDevice_FingerprintValidation(t *testing.T) {
	h := &Handler{}
	cases := []struct {
		name string
		fp   string
		want int
	}{
		{"valid 32-hex", "0123456789abcdef0123456789abcdef", http.StatusUnauthorized}, // past format, fails at claims (no token)
		{"colon injection", strings.Repeat("a", 31) + ":", http.StatusBadRequest},
		{"too short", "abc", http.StatusBadRequest},
		{"uppercase hex", strings.ToUpper("0123456789abcdef0123456789abcdef"), http.StatusBadRequest},
		{"megabyte blob", strings.Repeat("f", 900000), http.StatusBadRequest},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/devices/trusted",
			strings.NewReader(`{"user_id":"00000000-0000-0000-0000-000000000000","fingerprint":"`+c.fp+`"}`))
		req.Header.Set("Content-Type", "application/json")
		// attacker-controlled identity headers must be IGNORED once claims are enforced
		req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000000")
		w := httptest.NewRecorder()
		h.rememberDevice(w, req)
		if w.Code != c.want {
			t.Errorf("%s: got %d want %d (body %s)", c.name, w.Code, c.want, w.Body.String())
		}
	}
}

func TestValidDeviceFingerprint(t *testing.T) {
	if !validDeviceFingerprint("0123456789abcdef0123456789abcdef") {
		t.Error("canonical 32-hex must pass")
	}
	if validDeviceFingerprint("") || validDeviceFingerprint("abc") || validDeviceFingerprint(strings.Repeat("g", 32)) {
		t.Error("malformed must fail")
	}
}
