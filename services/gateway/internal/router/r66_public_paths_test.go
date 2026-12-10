package router

import (
	"strings"
	"testing"
)

// (#164 R66) management subpaths of the RFC-defined oauth endpoints must NOT
// be public - the old bare prefix match skipped JWT for them.
func TestPublicExactPaths_ExcludesManagementSubpaths(t *testing.T) {
	subpaths := []string{
		"/api/v1/oauth/jwks/rotate",
		"/api/v1/oauth/jwks/rotation-status",
		"/api/v1/oauth/introspect/batch",
		"/api/v1/oauth/token-events/stream",
		"/api/v1/oauth/device/approve",
		"/api/v1/oauth/device/verify",
		"/api/v1/oauth/introspection/stats",
		"/api/v1/oauth/introspection/config",
	}
	for _, sp := range subpaths {
		if publicExactPaths[sp] {
			t.Errorf("%s must not be an exact public path", sp)
		}
		for _, pp := range publicPaths {
			if strings.HasSuffix(pp, "/") && strings.HasPrefix(sp, pp) {
				t.Errorf("%s must not prefix-match public tree entry %q", sp, pp)
			}
		}
	}
}

// (#164 R66) the single-path RFC endpoints themselves stay public, and tree
// entries (trailing '/') keep prefix semantics.
func TestPublicExactPaths_RFCEndpointsStillPublic(t *testing.T) {
	for _, p := range []string{
		"/api/v1/oauth/token",
		"/api/v1/oauth/jwks",
		"/api/v1/oauth/revoke",
		"/api/v1/oauth/introspect",
		"/api/v1/auth/login",
		// RFC 8628 device authorization: the three names the OAuth service
		// answers must all be reachable without a token.
		"/api/v1/oauth/device",
		"/api/v1/oauth/device_authorization",
		"/api/v1/oauth/device_authorize",
	} {
		if !publicExactPaths[p] {
			t.Errorf("%s should remain an exact public path", p)
		}
	}
	for _, p := range []string{
		"/api/v1/auth/sms-otp/send", // tree entry /api/v1/auth/sms-otp/
		"/api/v1/auth/social/x",     // tree entry /api/v1/auth/social/
		"/scim/v2/Users",            // tree entry /scim/v2/
		"/.well-known/jwks.json",    // tree entry /.well-known/
	} {
		if publicExactPaths[p] {
			t.Errorf("%s is a tree match, not exact", p)
			continue
		}
		matched := false
		for _, pp := range publicPaths {
			if strings.HasSuffix(pp, "/") && strings.HasPrefix(p, pp) {
				matched = true
			}
		}
		if !matched {
			t.Errorf("%s should still match a public tree entry", p)
		}
	}
}
