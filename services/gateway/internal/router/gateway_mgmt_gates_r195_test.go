package router

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#389 R195) GET /gateway/routes + /gateway/middleware ran ungated in the
// pre-auth dispatch (only /routes/reload had been gated by R47) - any
// anonymous caller could dump the full route table (in-cluster backend
// URLs, per-route timeouts) and the middleware chain description.
func TestGateway_ManagementGETs_RequirePlatformAdmin(t *testing.T) {
	gw := newTestGateway(t) // JWKS-wired

	for _, path := range []string{"/api/v1/gateway/routes", "/api/v1/gateway/middleware"} {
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
			t.Errorf("%s admin GET must reach the handler (200), got %d", path, w2.Code)
		}
	}
}
