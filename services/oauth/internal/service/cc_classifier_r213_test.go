package service

import (
	"context"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// (#412 R213) the client_credentials wrong-secret message must contain a
// string the token-dispatch classifier matches ("invalid client
// credentials" was added to the match set in server.go) - guards the
// classifier contract from silent message drift back to invalid_grant.
func TestClientCredentials_WrongSecretMessage(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, _ := crypto.HashPassword("sekrit")
	if err := clientRepo.CreateClient(context.Background(), &domain.OAuthClient{
		ClientID:         "cc-client",
		TenantID:         testTenantID,
		Type:             domain.ClientTypeConfidential,
		GrantTypes:       []string{"client_credentials"},
		Scopes:           []string{"read"},
		Enabled:          true,
		ClientSecretHash: hash,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := svc.ClientCredentials(context.Background(), &ClientCredentialsRequest{
		TenantID:     testTenantID,
		ClientID:     "cc-client",
		ClientSecret: "wrong",
		Scope:        []string{"read"},
	})
	if err == nil {
		t.Fatal("wrong secret must be rejected")
	}
	msg := err.Error()
	if !strings.Contains(msg, "invalid client credentials") &&
		!strings.Contains(msg, "client authentication") {
		t.Fatalf("message must match the dispatch classifier, got %q (#412)", msg)
	}
}
