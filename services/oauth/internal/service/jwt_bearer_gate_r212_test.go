package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/golang-jwt/jwt/v5"
)

// (#411 R212) the jwt-bearer arm must authenticate clients like every
// sibling grant: confidential without secret -> unauthenticated; disabled
// client -> rejected (the emergency kill-switch now works on this arm).
// Both rejections fire before any user/assertion lookup, so no active
// user seeding is required.
func seedJWTBearerConfidential(t *testing.T, repo *mockClientRepo, enabled bool) {
	t.Helper()
	hash, _ := crypto.HashPassword("sekrit")
	if err := repo.CreateClient(context.Background(), &domain.OAuthClient{
		ClientID:                "conf-jwt",
		TenantID:                testTenantID,
		Type:                    domain.ClientTypeConfidential,
		GrantTypes:              []string{"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		Scopes:                  []string{"read"},
		Enabled:                 enabled,
		ClientSecretHash:        hash,
		TokenEndpointAuthMethod: "client_secret_basic",
	}); err != nil {
		t.Fatalf("seed confidential: %v", err)
	}
}

func confClientAssertion(t *testing.T, svc *OAuthService) string {
	t.Helper()
	return makeTestAssertion(t, svc, jwt.MapClaims{
		"iss": "conf-jwt",
		"sub": "11111111-1111-1111-1111-111111111111",
		"aud": "https://test.ggid.dev",
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
}

func TestJWTBearerGrant_ConfidentialNoSecret(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	seedJWTBearerConfidential(t, clientRepo, true)

	_, err := svc.JWTBearerGrant(context.Background(), &JWTBearerRequest{
		TenantID:  testTenantID,
		ClientID:  "conf-jwt",
		Assertion: confClientAssertion(t, svc),
	})
	if err == nil || !strings.Contains(err.Error(), "client authentication") {
		t.Fatalf("confidential without secret must be rejected, got %v (#411)", err)
	}
}

func TestJWTBearerGrant_WrongSecret(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	seedJWTBearerConfidential(t, clientRepo, true)

	_, err := svc.JWTBearerGrant(context.Background(), &JWTBearerRequest{
		TenantID:     testTenantID,
		ClientID:     "conf-jwt",
		ClientSecret: "wrong",
		Assertion:    confClientAssertion(t, svc),
	})
	if err == nil || !strings.Contains(err.Error(), "client authentication failed") {
		t.Fatalf("wrong secret must be rejected, got %v (#411)", err)
	}
}

func TestJWTBearerGrant_DisabledClient(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	seedJWTBearerConfidential(t, clientRepo, false)

	_, err := svc.JWTBearerGrant(context.Background(), &JWTBearerRequest{
		TenantID:     testTenantID,
		ClientID:     "conf-jwt",
		ClientSecret: "sekrit",
		Assertion:    confClientAssertion(t, svc),
	})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled client must be rejected, got %v (#411)", err)
	}
}
