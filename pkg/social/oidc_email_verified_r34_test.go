package social

// (#546 A5 R34 companion) the OIDC path never populated EmailVerified; the
// consumer (social_handler email linking) is fail-closed on it, so verified
// OIDC emails could never be linked. Pin the three claim shapes.

import "testing"

func TestUserInfoFromOIDCClaims_EmailVerified_R34(t *testing.T) {
	cases := []struct {
		name   string
		claim  any
		expect bool
	}{
		{"bool true", true, true},
		{"bool false", false, false},
		{"string true (some IdPs)", "true", true},
		{"string false", "false", false},
		{"absent", nil, false}, // fail-closed default
	}
	for _, c := range cases {
		claims := map[string]any{"sub": "u1", "email": "u@x.io"}
		if c.claim != nil {
			claims["email_verified"] = c.claim
		}
		ui := userInfoFromOIDCClaims("oidc-test", claims)
		if ui.EmailVerified != c.expect {
			t.Errorf("%s: EmailVerified want %v, got %v", c.name, c.expect, ui.EmailVerified)
		}
		if ui.Provider != "oidc-test" || ui.Email != "u@x.io" || ui.ExternalID != "u1" {
			t.Errorf("%s: basic fields mangled: %+v", c.name, ui)
		}
	}
}
