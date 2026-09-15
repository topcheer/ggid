package config

// (#692 R67) SAML role split: the real SP stack lives on AUTH, the IdP
// skeleton + SLO processor on OAUTH, per router.go publicPaths' documented
// intent. This pins the longest-prefix split so refactors cannot silently
// re-shadow the SP implementation.

import "testing"

func TestSAMLRoutesSplit_R67(t *testing.T) {
	cfg := Default()
	if got := cfg.Routes["/saml"]; got != "http://localhost:9001" {
		t.Errorf("SP stack must default to AUTH, got %s", got)
	}
	for _, idpKey := range []string{"/saml/idp", "/saml/slo"} {
		if got := cfg.Routes[idpKey]; got != "http://localhost:9005" {
			t.Errorf("IdP key %s must default to OAUTH, got %s", idpKey, got)
		}
	}
}
