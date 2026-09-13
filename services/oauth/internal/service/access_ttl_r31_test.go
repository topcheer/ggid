package service

// (#591 F1 R31) oauth access-token TTL was hardcoded 15m at four grant
// sites while auth exposes configurable access_token_ttl - the same RSA key
// family validated by the same gateway middleware. Pin: zero-value keeps the
// historical 15m; SetAccessTokenTTL overrides; non-positive values ignored.

import "testing"

func TestAccessTokenLifetime_DefaultsAndOverride(t *testing.T) {
	s := &OAuthService{}
	if got := s.accessTokenLifetime(); got != 15*60*1e9 {
		t.Fatalf("zero value must keep historical 15m, got %v", got)
	}
	s.SetAccessTokenTTL(5 * 60 * 1e9)
	if got := s.accessTokenLifetime(); got != 5*60*1e9 {
		t.Fatalf("override must apply, got %v", got)
	}
	s.SetAccessTokenTTL(0) // non-positive ignored, not a reset-to-default footgun
	if got := s.accessTokenLifetime(); got != 5*60*1e9 {
		t.Fatalf("non-positive Set must be ignored, got %v", got)
	}
}
