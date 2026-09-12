package server

// (#233 R99 F2) regression: the oauth relay whitelist must cover the OIDC/SAML
// protocol prefixes envoy/nginx front DIRECTLY to this service, and must NOT
// cover the /api/v1/oauth/* admin surfaces (fapi/dpop/issuer configs) nor any
// wildcard root that would swallow them.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOAuthRelayWhitelist_CoversProtocolNotAdmin(t *testing.T) {
	mustCover := []string{
		"/oauth/token", "/oauth/authorize", "/oauth/jwks", "/oauth/introspect",
		"/.well-known/openid-configuration", "/.well-known/jwks.json",
		"/saml/metadata", "/healthz", "/metrics",
	}
	for _, p := range mustCover {
		if !whitelistCovers(oauthRelayWhitelist, p) {
			t.Errorf("whitelist must cover %s (envoy/nginx direct-fronted protocol path)", p)
		}
	}
	mustNotCover := []string{
		"/api/v1/oauth/dpop/config",
		"/api/v1/oauth/redirect-uri-validation/config",
		"/api/v1/oauth/issuer/metadata",
		"/api/v1/users",
		"/api/v1/scim",
	}
	for _, p := range mustNotCover {
		if whitelistCovers(oauthRelayWhitelist, p) {
			t.Errorf("whitelist must NOT cover %s (admin surface - relay gate required)", p)
		}
	}
}

func whitelistCovers(wl []string, path string) bool {
	for _, w := range wl {
		if path == w || strings.HasPrefix(path, w) {
			return true
		}
	}
	return false
}

// (#563 R321) the envoy yaml's claimed second layer is real: whitelisted
// (envoy-direct) prefixes must strip client identity headers server-side.
func TestStripClientIdentityHeaders_R321(t *testing.T) {
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-User-ID")
		w.WriteHeader(http.StatusOK)
	})
	h := stripClientIdentityHeaders(next)

	req := httptest.NewRequest(http.MethodGet, "/oauth/consent", nil)
	req.Header.Set("X-User-ID", "spoofed-victim-id")
	req.Header.Set("X-Tenant-ID", "spoofed-tenant")
	req.Header.Set("X-Scopes", "admin")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if seen != "" {
		t.Fatalf("X-User-ID survived the strip on whitelisted path: %q (#563 R321)", seen)
	}
	// Non-whitelisted (relay-gated) paths must NOT be stripped.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/clients", nil)
	req2.Header.Set("X-User-ID", "gateway-set-id")
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if seen != "gateway-set-id" {
		t.Fatalf("relay-gated path wrongly stripped: %q (#563 R321)", seen)
	}
}
