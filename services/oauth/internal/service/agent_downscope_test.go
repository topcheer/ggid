package service

// (#70 R33) Regression: agent token exchange must downscope to the
// SUBJECT's actual grants - the agent's AllowedScopes come from the
// self-service registration body and must never widen privilege.

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// lowPrivSubjectToken signs a subject token granting only read:users.
func lowPrivSubjectToken(svc *OAuthService, sub string) string {
	claims := jwt.MapClaims{
		"sub":         sub,
		"iss":         "https://test.ggid.dev",
		"aud":         "https://test.ggid.dev",
		"iat":         time.Now().Unix(),
		"exp":         time.Now().Add(time.Hour).Unix(),
		"scope":       "read:users",
		"permissions": []string{"read:users"},
		"tenant_id":   testTenantID.String(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "test-kid"
	str, _ := token.SignedString(svc.keyProvider.Signer())
	return str
}

func TestExchangeAgentToken_SubjectDownscopingFailClosed(t *testing.T) {
	ResetAgentStore()
	svc, _, _, _ := newTestOAuthService()

	// Agent registered (self-service) with admin-grade AllowedScopes.
	agent, err := svc.RegisterAgent(context.Background(), &AgentRegistration{
		TenantID:      testTenantID,
		Name:          "EscalationBot",
		OwnerUserID:   uuid.New(),
		AllowedScopes: []string{"users:write", "roles:write", "oauth:admin"},
	})
	if err != nil {
		t.Fatalf("RegisterAgent failed: %v", err)
	}

	lowToken := lowPrivSubjectToken(svc, "user-lowpriv")

	// No explicit scope request: defaults to agent.AllowedScopes, none of
	// which the subject grants -> must fail closed (was: privilege
	// escalation to admin-scoped agent token).
	_, err = svc.ExchangeAgentToken(context.Background(), &AgentTokenExchangeRequest{
		TenantID:     testTenantID,
		SubjectToken: lowToken,
		AgentID:      agent.ID,
	})
	if err == nil {
		t.Fatal("exchange must fail closed when subject grants none of the agent scopes")
	}

	// Explicit request of an admin scope the agent allows but subject lacks.
	_, err = svc.ExchangeAgentToken(context.Background(), &AgentTokenExchangeRequest{
		TenantID:       testTenantID,
		SubjectToken:   lowToken,
		AgentID:        agent.ID,
		RequestedScope: []string{"users:write"},
	})
	if err == nil {
		t.Fatal("exchange must reject scopes the subject token does not grant")
	}

	// Agent allowing BOTH scopes; subject holds one: issued token carries
	// exactly the intersection.
	agent2, err := svc.RegisterAgent(context.Background(), &AgentRegistration{
		TenantID:      testTenantID,
		Name:          "ScopedBot",
		OwnerUserID:   uuid.New(),
		AllowedScopes: []string{"read:users", "users:write"},
	})
	if err != nil {
		t.Fatalf("RegisterAgent2 failed: %v", err)
	}
	resp, err := svc.ExchangeAgentToken(context.Background(), &AgentTokenExchangeRequest{
		TenantID:       testTenantID,
		SubjectToken:   lowToken,
		AgentID:        agent2.ID,
		RequestedScope: []string{"read:users", "users:write"},
	})
	if err != nil {
		t.Fatalf("exchange with intersecting scope failed: %v", err)
	}
	if resp.Scope != "read:users" {
		t.Fatalf("issued agent token must carry only the subject-granted scope, got %q", resp.Scope)
	}
}
