package middleware

// (#337 R148) regression: whitelisted (unauthenticated) paths must strip
// the gateway-injected identity headers before passing through - a caller
// reaching the service directly or via a non-gateway proxy (the envoy
// template routes /oauth without JWT authn) must not be able to forge
// X-User-ID/X-Tenant-ID and impersonate a user through /oauth/authorize
// or /oauth/consent.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRelayAuthPathOnly_WhitelistStripsIdentityHeaders(t *testing.T) {
	captured := map[string]string{}
	handler := RelayAuthPathOnly(InternalAuthConfig{
		Secret:    []byte("test-secret"),
		Whitelist: []string{"/healthz", "/oauth/"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"X-User-ID", "X-Tenant-ID", "X-Scopes", "X-User-Role", "X-Is-Admin", "X-User-Scopes"} {
			captured[h] = r.Header.Get(h)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=x", nil)
	for h, v := range map[string]string{
		"X-User-ID":     "victim-uuid",
		"X-Tenant-ID":   "tenant-uuid",
		"X-Scopes":      "openid admin",
		"X-User-Role":   "admin",
		"X-Is-Admin":    "true",
		"X-User-Scopes": "tenant:admin",
	} {
		req.Header.Set(h, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("whitelisted path must pass through, got %d", rec.Code)
	}
	for h, v := range captured {
		if v != "" {
			t.Errorf("identity header %s must be stripped on whitelisted paths, got %q", h, v)
		}
	}
}

func TestRelayAuthPathOnly_NonWhitelistUnaffected(t *testing.T) {
	handler := RelayAuthPathOnly(InternalAuthConfig{
		Secret:    []byte("test-secret"),
		Whitelist: []string{"/healthz"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Non-whitelisted path without relay signature -> rejected (401);
	// stripping never applies because the request never reaches the handler.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/something", nil)
	req.Header.Set("X-User-ID", "forged")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code == http.StatusOK {
		t.Fatal("non-whitelisted path without relay signature must not pass through")
	}
}
