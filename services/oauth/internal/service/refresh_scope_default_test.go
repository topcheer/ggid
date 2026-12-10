package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// A refresh without a scope parameter - what every SDK sends - is for the
// scope that was originally granted (RFC 6749 §6). It used to be read as "no
// scope": the access token came back without one, no ID token was issued, and
// the rotated token remembered the empty list, so the session never recovered.
func TestRefreshToken_WithoutAScopeParameterKeepsTheGrantedScope(t *testing.T) {
	svc, clientRepo, _, tokenRepo := newTestOAuthService()
	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-test-refresh-noscope",
		Name:       "Test",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	userID := uuid.New()
	granted := []string{"openid", "profile", "email", "offline_access"}
	current := "rt-first"
	tokenRepo.refreshTokens = append(tokenRepo.refreshTokens, &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  client.ID,
		UserID:    userID,
		TokenHash: hashTokenSHA256Helper(current),
		Scope:     granted,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})

	// Twice: the second refresh uses the token the first one rotated in.
	for round := 1; round <= 2; round++ {
		resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
			TenantID:     testTenantID,
			RefreshToken: current,
			ClientID:     client.ClientID,
		})
		if err != nil {
			t.Fatalf("refresh %d: %v", round, err)
		}
		if resp.IDToken == "" {
			t.Fatalf("refresh %d: no ID token although the grant has openid (OIDC Core §12)", round)
		}
		for _, scope := range granted {
			if !contains(strings.Fields(resp.Scope), scope) {
				t.Fatalf("refresh %d: scope %q is gone, the response says %q", round, scope, resp.Scope)
			}
		}
		// What the rotation remembered decides the next refresh.
		var rotated *domain.RefreshTokenRecord
		for _, record := range tokenRepo.refreshTokens {
			if record.TokenHash == hashTokenSHA256Helper(resp.RefreshToken) {
				rotated = record
			}
		}
		if rotated == nil {
			t.Fatalf("refresh %d: the rotated token was not stored", round)
		}
		if len(rotated.Scope) != len(granted) {
			t.Fatalf("refresh %d: the rotated token remembers %v, want %v", round, rotated.Scope, granted)
		}
		current = resp.RefreshToken
	}
}

// A scope that is asked for is still narrowed to the grant.
func TestRefreshToken_WithAScopeParameterOnlyWhatWasGranted(t *testing.T) {
	svc, clientRepo, _, tokenRepo := newTestOAuthService()
	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-test-refresh-subset",
		Name:       "Test",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)
	tokenRepo.refreshTokens = append(tokenRepo.refreshTokens, &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  client.ID,
		UserID:    uuid.New(),
		TokenHash: hashTokenSHA256Helper("rt-subset"),
		Scope:     []string{"openid", "profile", "email", "offline_access"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "rt-subset",
		ClientID:     client.ClientID,
		Scope:        []string{"profile", "admin"},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := strings.Fields(resp.Scope); len(got) != 1 || got[0] != "profile" {
		t.Fatalf("scope %v, want [profile] only", got)
	}
	if resp.IDToken != "" {
		t.Fatal("an ID token was issued although openid was not asked for")
	}
}
