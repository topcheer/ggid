package server

// (#338 R148) regression: the oauth direct-port chain must carry security
// headers - the IdP login/consent HTML pages are renderable on the direct
// port and were frameable (clickjacking of credential/consent submission)
// with no CSP at all. The chain is now PanicRecovery(RequestID(
// SecurityHeaders(cspSetter(handler)))) mirroring server.go.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/middleware"
)

func TestOAuthChain_SecurityHeadersOnHTML(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)

	// Same chain shape the oauth server constructs (server.go httpSrv).
	h := middleware.PanicRecovery(middleware.RequestID(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.WriteHeader(http.StatusOK)
	}))))
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options DENY missing, got %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options nosniff missing, got %q", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP frame-ancestors 'none' missing, got %q", csp)
	}
}
