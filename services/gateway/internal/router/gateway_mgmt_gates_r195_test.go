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
		"/api/v1/gateway/stats", // (#391 R196) traffic telemetry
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
		if w2.Code != http.StatusOK {
			t.Errorf("%s admin GET got %d, want %d", path, w2.Code, http.StatusOK)
		}
	}

	// (#718 R75) the 5-dim rate-limit dashboard is deleted (limiter never
	// injected, no enforcement entry). The endpoint must no longer answer the
	// dead-dashboard 503 - whatever handles the path now, it is not a fake
	// limiter control surface.
	req3 := adminRequest(http.MethodGet, "/api/v1/gateway/rate-limits")
	w3 := httptest.NewRecorder()
	gw.ServeHTTP(w3, req3)
	if w3.Code == http.StatusServiceUnavailable && strings.Contains(w3.Body.String(), "multi-dimensional") {
		t.Errorf("rate-limits dead dashboard still present: %d %s", w3.Code, w3.Body.String())
	}
}
