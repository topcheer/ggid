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

	ggidmw "github.com/ggid/ggid/pkg/middleware"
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

// (#796 R35) the standalone R321 strip layer was removed (it sat OUTSIDE
// RelayAuthPathOnly and deleted X-User-ID even for relay-signed requests,
// breaking the header-only consent approve path - empty-user consent tokens).
// The #563 spoofing protection now lives solely in the inner RelayAuthPathOnly:
// this test pins that semantics - unsigned forged identity headers on
// whitelisted (envoy-direct) prefixes are stripped THERE, while admin
// surfaces stay hard-gated by the relay signature.
func TestRelayAuthPathOnly_StripsUnsignedIdentity_R321_R35(t *testing.T) {
	var seen string
	var served bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-User-ID")
		served = true
		w.WriteHeader(http.StatusOK)
	})
	h := ggidmw.RelayAuthPathOnly(ggidmw.InternalAuthConfig{
		Secret:    []byte("test-internal-secret"),
		Whitelist: oauthRelayWhitelist,
	})(next)

	// Unsigned request on a whitelisted prefix: forged headers must vanish
	// before the handler sees them (the #563 R321 guarantee).
	req := httptest.NewRequest(http.MethodGet, "/oauth/consent", nil)
	req.Header.Set("X-User-ID", "spoofed-victim-id")
	req.Header.Set("X-Tenant-ID", "spoofed-tenant")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	// sa-139 completeness caveat: pin BOTH halves - the whitelisted path MUST
	// be served (consent loop fix depends on it) AND the forged header must
	// not survive.
	if !served {
		t.Fatalf("whitelisted unsigned request was not served (code %d) - consent approve path must stay reachable (#796)", rr.Code)
	}
	if seen != "" {
		t.Fatalf("forged X-User-ID survived on unsigned whitelisted request: %q (#563/#796)", seen)
	}

	// Admin surface (not whitelisted): no valid relay signature -> 401, never served.
	served = false
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/clients", nil)
	req2.Header.Set("X-User-ID", "gateway-set-id")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if served {
		t.Fatalf("relay-gated admin path served without signature (#233)")
	}
	if rr2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on unsigned admin path, got %d", rr2.Code)
	}
}
