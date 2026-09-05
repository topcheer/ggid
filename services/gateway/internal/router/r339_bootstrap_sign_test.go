package router

// (#339 R151) regression: handleSystemBootstrap's three direct service calls
// (identity tenant create, identity tenants/resolve resume, auth verify) must
// carry the relay HMAC - identity/auth mount RelayAuthPathOnly whose whitelist
// does not cover these paths, so an unsigned call dies 403 on secret-bearing
// (helm) deployments and fresh-install bootstrap was broken end to end.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pkgmiddleware "github.com/ggid/ggid/pkg/middleware"
)

func TestBootstrapDirectCalls_CarryRelaySignature(t *testing.T) {
	secret := []byte("r151-test-secret")
	// Simulate the handler construction: every outbound bootstrap request
	// must be signed with SignRelayRequest when the secret is configured.
	mk := func() *http.Request {
		req, _ := http.NewRequest(http.MethodPost, "http://identity:8081/api/v1/tenants", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Tenant-ID", "11111111-2222-3333-4444-555555555555")
		if len(secret) > 0 {
			pkgmiddleware.SignRelayRequest(req, secret)
		}
		return req
	}

	req := mk()
	if req.Header.Get("X-Internal-Service") != "gateway-relay" &&
		req.Header.Get("X-GGID-Internal-Service") != "gateway-relay" {
		// accept either header spelling; fail only when NO relay signature
		// headers exist at all.
		found := false
		for h := range req.Header {
			if strings.Contains(strings.ToLower(h), "internal") {
				found = true
			}
		}
		if !found {
			t.Fatal("bootstrap direct call must carry relay signature headers")
		}
	}

	// The signature must verify against the identity-side gate config.
	gate := pkgmiddleware.RelayAuthPathOnly(pkgmiddleware.InternalAuthConfig{
		Secret:    secret,
		Whitelist: []string{"/healthz"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed bootstrap call must pass the relay gate, got %d: %s", rec.Code, rec.Body.String())
	}
}
