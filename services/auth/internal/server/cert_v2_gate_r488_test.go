package server

// (R488 sa-70) pins:
// 1. The V2 certificate face is platform-gated (#739): unauthenticated and
//    tenant:admin callers get 403 on every arm; platform:admin passes the
//    gate. DELETE is an honest 501 (no backing store - the old bare 204
//    fabricated success).
// 2. (#740) pepper rotate/status and key rotation publish audit events;
//    a leaf (non-CA) certificate is rejected by the trust store (#741 is
//    pinned in pkg/truststore).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCertificatesV2PlatformGate_R488(t *testing.T) {
	h := &Handler{}
	arms := []struct {
		name, method, path string
	}{
		{"GET list", http.MethodGet, "/api/v1/certificates"},
		{"POST sign", http.MethodPost, "/api/v1/certificates/sign"},
		{"DELETE", http.MethodDelete, "/api/v1/certificates/cert-1"},
	}
	for _, arm := range arms {
		for _, tc := range []struct {
			scopes string
			want   int
		}{
			{"", http.StatusForbidden},
			{"tenant:admin", http.StatusForbidden},
		} {
			req := httptest.NewRequest(arm.method, arm.path, strings.NewReader(`{"cn":"x"}`))
			if tc.scopes != "" {
				req.Header.Set("X-Scopes", tc.scopes)
			}
			w := httptest.NewRecorder()
			h.handleCertificatesV2(w, req)
			if w.Code != tc.want {
				t.Errorf("%s (%q): got %d want %d", arm.name, tc.scopes, w.Code, tc.want)
			}
		}
	}
	// platform:admin passes the gate: GET returns the (fabricated) list -
	// data itself is #53-family, only the gate is pinned here.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/certificates", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleCertificatesV2(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("GET platform:admin: got %d want 200", w.Code)
	}
	// DELETE must be an honest 501, not a fabricated 204.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/certificates/cert-1", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w = httptest.NewRecorder()
	h.handleCertificatesV2(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("DELETE platform:admin: got %d want 501", w.Code)
	}
}
