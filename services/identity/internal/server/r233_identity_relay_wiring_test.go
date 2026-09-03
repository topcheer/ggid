package server

// (#233 R99 F2) regression: the identity relay whitelist must stay minimal -
// probes + public tenants/resolve only. Any /api/v1/* authorization surface
// trusting gateway-injected identity headers must remain relay-gated.

import (
	"strings"
	"testing"
)

func TestIdentityRelayWhitelist_Minimal(t *testing.T) {
	for _, w := range identityRelayWhitelist {
		if strings.HasPrefix(w, "/api/v1/") && w != "/api/v1/tenants/resolve" {
			t.Errorf("whitelist entry %s is an API surface - only tenants/resolve is public", w)
		}
	}
	mustNotCover := []string{"/api/v1/users", "/api/v1/tenants", "/api/v1/impersonate", "/api/v1/scim"}
	for _, p := range mustNotCover {
		for _, w := range identityRelayWhitelist {
			if strings.HasPrefix(p, w) {
				t.Errorf("whitelist %s would bypass the relay gate for %s", w, p)
			}
		}
	}
}
