package middleware

// (#337 R148/R149) regression: whitelisted (unauthenticated) paths strip the
// gateway-injected identity headers UNLESS the request carries a valid
// gateway relay HMAC (which proves it transited the gateway where the
// identity headers were re-derived from a verified JWT - the consent
// approve path is header-only). Direct/non-gateway callers cannot forge
// the signature, so their headers are always stripped.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func r339Chain(t *testing.T) (http.Handler, *map[string]string) {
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
	return handler, &captured
}

func TestRelayAuthPathOnly_WhitelistStripsIdentityHeaders(t *testing.T) {
	handler, captured := r339Chain(t)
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
	for h, v := range *captured {
		if v != "" {
			t.Errorf("unsigned identity header %s must be stripped on whitelisted paths, got %q", h, v)
		}
	}
}

func TestRelayAuthPathOnly_WhitelistKeepsHeadersWithValidRelaySignature(t *testing.T) {
	handler, captured := r339Chain(t)
	req := httptest.NewRequest(http.MethodGet, "/oauth/consent?client_id=x", nil)
	req.Header.Set("X-User-ID", "real-user-uuid")
	// The gateway signs every relayed request (#233) - simulate it.
	SignRelayRequest(req, []byte("test-secret"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("gateway-signed whitelisted request must pass through, got %d", rec.Code)
	}
	if got := (*captured)["X-User-ID"]; got != "real-user-uuid" {
		t.Errorf("gateway-signed request must keep its identity header, got %q", got)
	}
}

func TestRelayAuthPathOnly_WhitelistStripsOnForgedSignature(t *testing.T) {
	handler, captured := r339Chain(t)
	req := httptest.NewRequest(http.MethodGet, "/oauth/consent?client_id=x", nil)
	req.Header.Set("X-User-ID", "forged-user")
	SignRelayRequest(req, []byte("wrong-secret"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("whitelisted path still passes through (strip is silent), got %d", rec.Code)
	}
	if got := (*captured)["X-User-ID"]; got != "" {
		t.Errorf("forged signature must strip identity headers, got %q", got)
	}
}

func TestRelayAuthPathOnly_WhitelistStripsOnHeaderSwapReplay(t *testing.T) {
	handler, captured := r339Chain(t)
	req := httptest.NewRequest(http.MethodGet, "/oauth/consent?client_id=x", nil)
	// Sign as the gateway would for user A, then swap the header to user B
	// (captured-signature identity swap within the replay window).
	req.Header.Set("X-User-ID", "user-A")
	req.Header.Set("X-Tenant-ID", "tenant-A")
	SignRelayRequest(req, []byte("test-secret"))
	req.Header.Set("X-User-ID", "user-B")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("whitelisted path still passes through (strip is silent), got %d", rec.Code)
	}
	if got := (*captured)["X-User-ID"]; got != "" {
		t.Errorf("identity-swapped replay must strip identity headers, got %q", got)
	}
}

func TestRelayAuthPathOnly_NonWhitelistUnaffected(t *testing.T) {
	handler, _ := r339Chain(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/something", nil)
	req.Header.Set("X-User-ID", "forged")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code == http.StatusOK {
		t.Fatal("non-whitelisted path without relay signature must not pass through")
	}
}
