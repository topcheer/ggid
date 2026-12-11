package social

import (
	"encoding/json"
	"testing"
)

// Apple documents email_verified and is_private_email as "string or bool". Its
// ID tokens carry booleans. This package's fixtures carried only the string
// form, so the string-only reading was never exercised against the real shape,
// and the first real sign-in (production, 2026-12-11) failed in the parser after
// Apple had already accepted the code exchange. These tests hold both shapes.

func TestAppleProfile_FlagShapes(t *testing.T) {
	cases := []struct {
		name         string
		claims       string
		verified     bool
		privateEmail bool
	}{
		{"booleans, as Apple sends them", `{"sub":"a","email_verified":true,"is_private_email":false}`, true, false},
		{"booleans, false", `{"sub":"a","email_verified":false,"is_private_email":true}`, false, true},
		{"strings, the documented alternative", `{"sub":"a","email_verified":"true","is_private_email":"true"}`, true, true},
		{"strings, false", `{"sub":"a","email_verified":"false","is_private_email":"false"}`, false, false},
		{"one of each", `{"sub":"a","email_verified":true,"is_private_email":"false"}`, true, false},
		{"absent: the address flag travels only with the address", `{"sub":"a"}`, false, false},
		{"null", `{"sub":"a","email_verified":null,"is_private_email":null}`, false, false},
		{"a shape nobody documented is not a verification", `{"sub":"a","email_verified":"yes","is_private_email":1}`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p appleProfile
			if err := json.Unmarshal([]byte(tc.claims), &p); err != nil {
				t.Fatalf("parse %s: %v", tc.claims, err)
			}
			if bool(p.EmailVerified) != tc.verified || bool(p.IsPrivateEmail) != tc.privateEmail {
				t.Errorf("flags = verified %v, private %v; want %v, %v",
					p.EmailVerified, p.IsPrivateEmail, tc.verified, tc.privateEmail)
			}
		})
	}
}

// The verified read, with the token in the shape Apple returns today.
func TestVerifyAppleIDToken_BooleanFlags(t *testing.T) {
	m := newAppleMock(t)
	claims := with(appleClaims(), "aud", "dev.ggid.auth.apple")
	claims["email_verified"] = true
	claims["is_private_email"] = true
	m.signIDToken(t, claims)

	profile, err := verifyAppleIDToken(mockCtx(m.ts.URL), m.idToken, "dev.ggid.auth.apple")
	if err != nil {
		t.Fatalf("verifyAppleIDToken: %v", err)
	}
	if !profile.EmailVerified || !profile.IsPrivateEmail {
		t.Errorf("flags = verified %v, private %v; want both true", profile.EmailVerified, profile.IsPrivateEmail)
	}
	if profile.Email != "someone@privaterelay.appleid.com" {
		t.Errorf("Email = %q", profile.Email)
	}
}

// The native sheet's code, exchanged and read end to end, with boolean flags:
// the request that failed in production.
func TestAppleNativeCode_BooleanFlagsAsAppleSendsThem(t *testing.T) {
	for _, tc := range []struct {
		name     string
		verified bool
	}{
		{"verified address", true},
		{"unverified address", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newAppleMock(t)
			claims := with(appleClaims(), "aud", "gg.ai.mingli")
			claims["sub"] = "native-bool"
			claims["email_verified"] = tc.verified
			claims["is_private_email"] = true
			m.signIDToken(t, claims)
			ac := newNativeAppleConnector(t, m)

			info, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-bool", "gg.ai.mingli", `{}`)
			if err != nil {
				t.Fatalf("HandleNativeCode: %v", err)
			}
			if info.EmailVerified != tc.verified || info.ExternalID != "native-bool" ||
				info.Email != "someone@privaterelay.appleid.com" {
				t.Errorf("identity = %+v; want the ID token's address, verified %v", info, tc.verified)
			}
		})
	}
}
