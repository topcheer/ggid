package service

import (
	"context"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// TestResolveAudience verifies the fallback behavior of the audience helper.
func TestResolveAudience(t *testing.T) {
	if got := resolveAudience("https://api.example.com", "client-1"); got != "https://api.example.com" {
		t.Errorf("resolveAudience with request = %q", got)
	}
	if got := resolveAudience("", "client-1"); got != "client-1" {
		t.Errorf("resolveAudience fallback = %q, want client-1", got)
	}
}

// TestClientCredentials_Audience verifies the Auth0-style audience parameter
// lands in the access token's aud claim (RFC 8707-style targeting), while the
// default (no audience) keeps the legacy client_id behavior.
func TestClientCredentials_Audience(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	tenantID := uuid.New()

	result, _ := svc.CreateClient(context.Background(), &CreateClientInput{
		TenantID:   tenantID,
		Name:       "m2m-aud",
		Type:       domain.ClientTypeConfidential,
		GrantTypes: []string{"client_credentials"},
	})

	// 1. Explicit audience → aud = audience (Auth0 migration compat).
	resp, err := svc.ClientCredentials(context.Background(), &ClientCredentialsRequest{
		TenantID:     tenantID,
		ClientID:     result.Client.ClientID,
		ClientSecret: result.ClientSecret,
		Audience:     "https://api.example.com",
	})
	if err != nil {
		t.Fatalf("ClientCredentials: %v", err)
	}
	if got := parseAudClaim(t, resp.AccessToken); got != "https://api.example.com" {
		t.Errorf("aud = %q, want https://api.example.com", got)
	}

	// 2. No audience → aud defaults to client_id.
	resp2, err := svc.ClientCredentials(context.Background(), &ClientCredentialsRequest{
		TenantID:     tenantID,
		ClientID:     result.Client.ClientID,
		ClientSecret: result.ClientSecret,
	})
	if err != nil {
		t.Fatalf("ClientCredentials: %v", err)
	}
	if got := parseAudClaim(t, resp2.AccessToken); got != result.Client.ClientID {
		t.Errorf("default aud = %q, want %q (client_id)", got, result.Client.ClientID)
	}
}

func parseAudClaim(t *testing.T, token string) string {
	t.Helper()
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(token, claims)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}
	aud, _ := claims["aud"].(string)
	return aud
}

// (#485(E) R277) registered allowlist bounds the caller's audience choice;
// unregistered clients keep the permissive default.
func TestResolveAudience_AllowlistEnforced(t *testing.T) {
	SetClientAudiences("client-reg", []string{"https://api.example.com"})
	defer SetClientAudiences("client-reg", nil)

	// in-list: honored
	if got := resolveAudience("https://api.example.com", "client-reg"); got != "https://api.example.com" {
		t.Errorf("in-list audience rejected: %q", got)
	}
	// out-of-list: falls back (no self-selected recipient)
	if got := resolveAudience("https://evil.example.net", "client-reg"); got != "client-reg" {
		t.Errorf("out-of-list audience leaked: %q", got)
	}
	// reserved: still rejected even if in-list
	SetClientAudiences("client-reg2", []string{"introspection"})
	if got := resolveAudience("introspection", "client-reg2"); got != "client-reg2" {
		t.Errorf("reserved audience leaked: %q", got)
	}
	// unregistered client: permissive default preserved
	if got := resolveAudience("https://any.example.com", "client-unreg"); got != "https://any.example.com" {
		t.Errorf("unregistered client regressed: %q", got)
	}
}
