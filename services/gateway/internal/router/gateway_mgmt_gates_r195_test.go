package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#389 R195 + #391 R196) management GETs under /gateway/* ran ungated in
// the pre-auth dispatch (only /routes/reload had been gated by R47) - each
// leaked admin material to anonymous callers: the route table (#389), the
// middleware chain (#389), the rate-limit tier budget (#391), traffic
// telemetry (#391).
func TestGateway_ManagementGETs_RequirePlatformAdmin(t *testing.T) {
	gw := newTestGateway(t) // JWKS-wired

	for _, path := range []string{
		"/api/v1/gateway/routes",
		"/api/v1/gateway/middleware",
		"/api/v1/gateway/rate-limits", // (#391 R196) evasion-tuning tier dump
		"/api/v1/gateway/stats",       // (#391 R196) traffic telemetry
	} {
		// Anonymous: must not reach the handler.
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		gw.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Errorf("%s anonymous GET must be 401/403, got %d", path, w.Code)
		}

		// Signed platform-admin token: must reach the handler (200 dump).
		req2 := adminRequest(http.MethodGet, path)
		w2 := httptest.NewRecorder()
		gw.ServeHTTP(w2, req2)
		// (#460 R253) /rate-limits is the one management GET that legitimately
		// 503s in the test server: multiDimLimiter is nil and the handler now
		// reports that honestly (was: 200 + error body, the pre-migration bug).
		wantOK := http.StatusOK
		if strings.Contains(path, "/rate-limits") {
			wantOK = http.StatusServiceUnavailable
		}
		if w2.Code != wantOK {
			t.Errorf("%s admin GET got %d, want %d", path, w2.Code, wantOK)
		}
	}
}
