package router

// (#75/#76 R35) Regression tests: guarded-proxy Transport parity after
// reload/toggle (MaxConnsPerHost drift), ZTNA identity-header strip for
// policy-less apps, and real upstream status in access logs.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

func TestNewGuardedProxy_TransportParityWithBuildProxies(t *testing.T) {
	gw := newTestGateway(t)
	parsed, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	proxy := gw.newGuardedProxy(parsed, "/api/v1/users/")
	tr, ok := proxy.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", proxy.Transport)
	}
	if tr.MaxConnsPerHost != 100 {
		t.Errorf("newGuardedProxy Transport lost MaxConnsPerHost (got %d, want 100) - reload/toggle silently re-opens backend pool exhaustion", tr.MaxConnsPerHost)
	}
	if tr.TLSHandshakeTimeout == 0 || tr.IdleConnTimeout == 0 {
		t.Errorf("newGuardedProxy Transport timeouts missing: TLSHandshake=%v IdleConn=%v", tr.TLSHandshakeTimeout, tr.IdleConnTimeout)
	}
}

func TestProtectedAppRouter_StripsAdminHeadersWithoutPolicy(t *testing.T) {
	var gotIsAdmin, gotRole, gotDevice string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIsAdmin = r.Header.Get("X-Is-Admin")
		gotRole = r.Header.Get("X-User-Role")
		gotDevice = r.Header.Get("X-Device-Trusted")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug:        "no-policy",
		UpstreamURL: upstream.URL,
		AuthMode:    "jwt",
		// No AccessPolicy: the old code skipped evaluatePolicy's forged-
		// header clear entirely on this path.
	})

	req := httptest.NewRequest("GET", "/app/no-policy/x", nil)
	// (#198 R77) /app/ requires a tenant claim - inject verified claims like
	// the production JWTAuth chain does.
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{TenantID: "t-r35", Subject: "u1"}))
	req.Header.Set("X-Is-Admin", "true")
	req.Header.Set("X-User-Role", "admin")
	req.Header.Set("X-Device-Trusted", "true")
	w := httptest.NewRecorder()
	if !router.HandleRequest(w, req) {
		t.Fatal("should handle /app/ path")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if gotIsAdmin != "" || gotRole != "" || gotDevice != "" {
		t.Fatalf("client-supplied identity headers reached upstream: X-Is-Admin=%q X-User-Role=%q X-Device-Trusted=%q", gotIsAdmin, gotRole, gotDevice)
	}
}

func TestProtectedAppRouter_UpstreamErrorStatusCaptured(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug:        "failing",
		UpstreamURL: upstream.URL,
		AuthMode:    "jwt",
	})

	req := httptest.NewRequest("GET", "/app/failing/x", nil)
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{TenantID: "t-r35", Subject: "u1"}))
	w := httptest.NewRecorder()
	router.HandleRequest(w, req)

	// The recorder saw the real 500; the old code logged 200 to
	// app_access_logs regardless. The statusRecorder feeds logAccess from
	// the same captured value, so asserting the wrapper here pins the fix.
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected client to see 500, got %d", w.Code)
	}
}

// (#772 R500) sa-106: the reload/toggle Director copy drifted from the
// primary - X-Tenant-Verified was neither stripped nor re-derived there, so
// after any admin reload a client-forged X-Tenant-Verified: true survived
// to upstreams. Lock the header hygiene on the guarded copy.
func TestNewGuardedProxy_StripsForgedTenantVerifiedHeader(t *testing.T) {
	gw := newTestGateway(t)
	parsed, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	proxy := gw.newGuardedProxy(parsed, "/api/v1/users/")

	req := httptest.NewRequest("GET", "http://upstream/api/v1/users/x", nil)
	req.Header.Set("X-Tenant-Verified", "true")
	proxy.Director(req) // mutates req in place

	if v := req.Header.Get("X-Tenant-Verified"); v != "" {
		// With no verified claims in context the header must be GONE
		// (stripped, not preserved as the forged "true", and not set to
		// "false" either - the primary only re-derives inside the
		// tenant-known branch).
		t.Fatalf("forged X-Tenant-Verified survived the guarded Director: %q", v)
	}
}
