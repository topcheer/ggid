package server

// (#233 R99 F2) regression: the oauth relay whitelist must cover the OIDC/SAML
// protocol prefixes envoy/nginx front DIRECTLY to this service, and must NOT
// cover the /api/v1/oauth/* admin surfaces (fapi/dpop/issuer configs) nor any
// wildcard root that would swallow them.

import (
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
