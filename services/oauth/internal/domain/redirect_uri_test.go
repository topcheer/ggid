package domain

import "testing"

func TestValidateRedirectURI(t *testing.T) {
	cases := []struct {
		uri        string
		privateUse bool
		ok         bool
	}{
		// Web URIs, as before.
		{"https://app.example.com/callback", false, true},
		{"http://localhost:3000/callback", false, true},
		{"https://app.example.com/cb?partner=1", false, true},

		// Private-use URIs of native apps: reverse-DNS scheme, no fragment.
		{"gg.ai.debugagents:/oauth/callback", true, true},
		{"com.example.app://oauth/callback", true, true},
		{"com.example.app:callback", true, true},
		{"dev.ggid.web:/cb?source=apple", true, true},

		// Bare words are not reverse-DNS: any app on the device could claim
		// the same scheme.
		{"myapp:/callback", false, false},
		{"callback", false, false},

		// Fragments, empty or not.
		{"gg.ai.debugagents:/oauth/callback#token", false, false},
		{"gg.ai.debugagents:/oauth/callback#", false, false},

		// Userinfo.
		{"gg.ai.debugagents://user@host/cb", false, false},

		// Not canonical: another spelling of the same URI.
		{"GG.AI.DebugAgents:/oauth/callback", false, false},
		{"gg.ai.debugagents:/call back", false, false},

		// Schemes that were never allowed stay that way.
		{"javascript:alert(1)", false, false},
		{"data:text/html,1", false, false},
		{"file:///tmp/x", false, false},
		{"/relative/callback", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		privateUse, err := ValidateRedirectURI(tc.uri)
		if tc.ok && err != nil {
			t.Errorf("%q: want accepted, got %v", tc.uri, err)
			continue
		}
		if !tc.ok && err == nil {
			t.Errorf("%q: want rejected, accepted (private-use=%v)", tc.uri, privateUse)
			continue
		}
		if privateUse != tc.privateUse {
			t.Errorf("%q: private-use = %v, want %v", tc.uri, privateUse, tc.privateUse)
		}
	}
}

// A private-use URI passes exactly as it was written, so that the comparison
// made at the authorize endpoint is against the registered bytes.
func TestValidateRedirectURI_PrivateUseRoundTrips(t *testing.T) {
	const uri = "gg.ai.debugagents:/oauth/callback"
	if privateUse, err := ValidateRedirectURI(uri); err != nil || !privateUse {
		t.Fatalf("want the app's callback accepted as private-use, got %v / %v", privateUse, err)
	}
	c := &OAuthClient{Type: ClientTypePublic, RedirectURIs: []string{uri}}
	if !c.ValidateRedirectURI(uri) {
		t.Fatalf("the registered callback must match itself at authorize time")
	}
	if c.ValidateRedirectURI(uri+"/") || c.ValidateRedirectURI("https://gg.ai.debugagents/oauth/callback") {
		t.Fatalf("a different spelling must not match")
	}
}
