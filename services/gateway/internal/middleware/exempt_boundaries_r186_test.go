package middleware

import "testing"

// (R186 followup, sa-127) pin the delimiter semantics of the consent-exempt
// and RBAC-exempt whitelists - non-slash entries are EXACT matches, slash
// entries are prefixes. Same family as TestWhitelistMatch_DelimiterBoundaries
// (identity relay gate, 985bfbf80).

func TestIsConsentExempt_DelimiterBoundaries(t *testing.T) {
	cases := []struct {
		path string
		want bool
		desc string
	}{
		{"/healthz", true, "exact entry"},
		{"/healthz/live", false, "non-slash entry does not cover sub-routes (JWT-less probes pass through CheckConsent's unauthenticated branch)"},
		{"/api/v1/auth/register", true, "exact register"},
		{"/api/v1/auth/registerX", false, "suffix-glued sibling must NOT be exempt"},
		{"/api/v1/tenants/resolve", true, "exact resolve"},
		// NOTE: still true, but via the intentional "/api/v1/tenants/"
		// slash entry (tenant subtree is consent-exempt by design) - the
		// non-slash resolve entry itself no longer contributes.
		{"/api/v1/tenants/resolve-anything", true, "tenants/ slash entry intentionally covers the subtree"},
		{"/api/v1/mfa/challenge", true, "slash entry keeps prefix"},
		{"/api/v1/mfaX", false, "slash entry does not glue"},
	}
	for _, c := range cases {
		if got := isConsentExempt(c.path); got != c.want {
			t.Errorf("%s: isConsentExempt(%q) = %v, want %v", c.desc, c.path, got, c.want)
		}
	}
}

func TestIsRBACExempt_DelimiterBoundaries(t *testing.T) {
	SetRBACExemptPrefixes([]string{"/api/v1/system/status", "/api/v1/oauth/token", "/oauth/"})
	defer SetRBACExemptPrefixes(nil)

	cases := []struct {
		path string
		want bool
		desc string
	}{
		{"/api/v1/oauth/token", true, "exact"},
		{"/api/v1/oauth/token-events", false, "non-slash entry must NOT exempt siblings"},
		{"/oauth/token", true, "slash entry keeps prefix"},
		{"/oauthX", false, "slash entry does not glue"},
	}
	for _, c := range cases {
		if got := isRBACExempt(c.path); got != c.want {
			t.Errorf("%s: isRBACExempt(%q) = %v, want %v", c.desc, c.path, got, c.want)
		}
	}
}

// (R187) 5th whitelistMatch-family site: session isPublicPath.
func TestIsPublicPath_DelimiterBoundaries(t *testing.T) {
	cases := []struct {
		path string
		want bool
		desc string
	}{
		{"/oauth/token", true, "exact"},
		{"/oauth/token-events", false, "non-slash entry must NOT exempt siblings"},
		{"/api/v1/auth/verify", true, "exact"},
		{"/api/v1/auth/verifyX", false, "suffix-glued sibling rejected"},
		{"/oauth/.well-known/oauth-authorization-server", true, "slash entry keeps prefix"},
		{"/healthz", true, "trailing exact check"},
		{"/api/v1/users", false, "protected path"},
	}
	for _, c := range cases {
		if got := isPublicPath(c.path); got != c.want {
			t.Errorf("%s: isPublicPath(%q) = %v, want %v", c.desc, c.path, got, c.want)
		}
	}
}
