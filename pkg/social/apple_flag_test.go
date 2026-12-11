package social

import (
	"encoding/json"
	"testing"
	"time"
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

// appleTokenShape is a Sign in with Apple ID token with every value replaced:
// the structure and the JSON types are the point. email_verified and
// is_private_email are booleans, as in the token Apple returned on 2026-12-11.
// The other claims are the ones Apple documents for the ID token; that page
// was not re-read on the day this was written. This package reads four of
// them and has to leave the rest alone whatever their type (a boolean
// nonce_supported, a numeric real_user_status and auth_time). Keep this as a
// whole token: the tests above pin the two flags, this one pins everything
// else Apple sends alongside them.
const appleTokenShape = `{
	"iss": "https://appleid.apple.com",
	"aud": "com.example.app",
	"sub": "001234.5ef6a7b8c9d0e1f2a3b4c5d6e7f8a9b0.1234",
	"iat": 1760000000,
	"exp": 1760003600,
	"auth_time": 1760000000,
	"nonce": "replaced-nonce",
	"nonce_supported": true,
	"email": "replaced@example.invalid",
	"email_verified": true,
	"is_private_email": true,
	"real_user_status": 2,
	"transfer_sub": "replaced-transfer-sub"
}`

// appleShapeClaims is appleTokenShape as claims to sign for the given audience.
// It refuses to hand out the sample if its flags are no longer booleans: a
// sample edited back to strings would make the tests below prove nothing.
func appleShapeClaims(t *testing.T, audience string) map[string]any {
	t.Helper()
	claims := map[string]any{}
	if err := json.Unmarshal([]byte(appleTokenShape), &claims); err != nil {
		t.Fatalf("the sample is not JSON: %v", err)
	}
	for _, flag := range []string{"email_verified", "is_private_email"} {
		if _, ok := claims[flag].(bool); !ok {
			t.Fatalf("%s is %T in appleTokenShape; Apple sends it as a boolean", flag, claims[flag])
		}
	}
	// The sample's dates are placeholders; a verified read needs a live exp.
	claims["aud"] = audience
	claims["exp"] = time.Now().Add(time.Hour).Unix()
	return claims
}

// The verified read of a whole ID token in the shape Apple returns.
func TestVerifyAppleIDToken_FullTokenShape(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, appleShapeClaims(t, "dev.ggid.auth.apple"))

	profile, err := verifyAppleIDToken(mockCtx(m.ts.URL), m.idToken, "dev.ggid.auth.apple")
	if err != nil {
		t.Fatalf("verifyAppleIDToken: %v", err)
	}
	if profile.Sub != "001234.5ef6a7b8c9d0e1f2a3b4c5d6e7f8a9b0.1234" ||
		profile.Email != "replaced@example.invalid" ||
		!profile.EmailVerified || !profile.IsPrivateEmail {
		t.Errorf("profile = sub %q, email %q, verified %v, private %v", profile.Sub, profile.Email, profile.EmailVerified, profile.IsPrivateEmail)
	}
}

// The native sheet's code, exchanged and read end to end, for a whole ID
// token in the shape Apple returns.
func TestAppleNativeCode_FullTokenShape(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, appleShapeClaims(t, "gg.ai.mingli"))
	ac := newNativeAppleConnector(t, m)

	info, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-shape", "gg.ai.mingli", `{}`)
	if err != nil {
		t.Fatalf("HandleNativeCode: %v", err)
	}
	if info.ExternalID != "001234.5ef6a7b8c9d0e1f2a3b4c5d6e7f8a9b0.1234" || info.Email != "replaced@example.invalid" ||
		!info.EmailVerified {
		t.Errorf("identity = external id %q, email %q, verified %v", info.ExternalID, info.Email, info.EmailVerified)
	}
}
