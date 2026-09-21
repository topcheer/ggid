package router

// (R85 whitelist-sync) The shared spoofable-header strip list must carry
// X-User-Email and X-Role. Identity's own relay-whitelist strip list
// (identityStripClientHeaders, #706 R71) already treats both as
// identity-semantics headers and strips them on whitelisted paths, but
// the gateway list had drifted: both headers rode through the director
// and the ZTNA leg untouched. Neither is gateway-injected and both have
// zero consumers repo-wide today (latent gap), so this pin guards the
// defense-in-depth sync - if a future handler starts trusting either
// header, the strip (not passthrough) is the inherited default.

import (
	"net/http"
	"testing"
)

func TestSpoofableIdentityHeaders_EmailRoleSyncPinned_R85(t *testing.T) {
	in := map[string]bool{}
	for _, h := range spoofableIdentityHeaders {
		in[h] = true
	}
	for _, h := range []string{"X-User-Email", "X-Role"} {
		if !in[h] {
			t.Errorf("shared strip list lost %q - a client-forged value rides through the director and ZTNA leg again (R85 whitelist-sync)", h)
		}
	}
}

func TestStripSpoofableIdentityHeaders_RemovesEmailRole_R85(t *testing.T) {
	hh := http.Header{}
	hh.Set("X-User-Email", "attacker@evil.example")
	hh.Set("X-Role", "super-admin")
	stripSpoofableIdentityHeaders(hh)
	for _, name := range []string{"X-User-Email", "X-Role"} {
		if got := hh.Get(name); got != "" {
			t.Errorf("%q survived the strip (value %q)", name, got)
		}
	}
}
