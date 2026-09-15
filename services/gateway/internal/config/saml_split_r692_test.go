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

// (#697 R68) route-ownership fixes: three documented/public faces that 404'd
// through the gateway because the prefix routed to a service without the
// implementation.
func TestRouteOwnership_R68(t *testing.T) {
	cfg := Default()
	if got := cfg.Routes["/api/v1/idp"]; got != "http://localhost:9001" {
		t.Errorf("idp config implemented only in AUTH, got %s", got)
	}
	if got := cfg.Routes["/api/v1/admin/rls"]; got != "http://localhost:9002" {
		t.Errorf("RLS enable/status/test implemented only in IDENTITY, got %s", got)
	}
	if got := cfg.Routes["/api/v1/self-service/privacy"]; got != "http://localhost:9002" {
		t.Errorf("GDPR delete-account implemented only in IDENTITY, got %s", got)
	}
}
