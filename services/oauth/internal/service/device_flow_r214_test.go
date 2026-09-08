package service

import (
	"context"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

func seedDeviceClient(t *testing.T, repo *mockClientRepo, enabled bool) {
	t.Helper()
	hash, _ := crypto.HashPassword("sekrit")
	if err := repo.CreateClient(context.Background(), &domain.OAuthClient{
		ClientID:         "dev-client",
		TenantID:         testTenantID,
		Type:             domain.ClientTypePublic,
		GrantTypes:       []string{"urn:ietf:params:oauth:grant-type:device_code"},
		Scopes:           []string{"read", "write"},
		Enabled:          enabled,
		ClientSecretHash: hash,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func resetDeviceStores(t *testing.T) {
	t.Helper()
	deviceCodeMu.Lock()
	deviceCodeStore = make(map[string]*DeviceCodeInfo)
	userCodeIndex = make(map[string]string)
	deviceCodeMu.Unlock()
}

// (#413 R214) initiation validates the client (existence + enabled) and
// clamps scopes to the registered set.
func TestDeviceAuthorization_ClientValidation(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	resetDeviceStores(t)

	// Unknown client -> invalid_client.
	_, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: testTenantID, ClientID: "nope", Scope: []string{"read"},
	})
	if err == nil || err.Error() != "invalid_client" {
		t.Fatalf("unknown client must be rejected, got %v (#413)", err)
	}

	// Disabled client -> rejected.
	seedDeviceClient(t, clientRepo, false)
	_, err = svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: testTenantID, ClientID: "dev-client", Scope: []string{"read"},
	})
	if err == nil || err.Error() != "client is disabled" {
		t.Fatalf("disabled client must be rejected, got %v (#413)", err)
	}

	// Enabled client, out-of-set scope clamped to the intersection.
	resetDeviceStores(t)
	clientRepo2 := newMockClientRepo()
	svc2, _, _, _ := newTestOAuthService()
	_ = clientRepo2
	// reuse first svc with a fresh enabled client
	clientRepo.clients = make(map[string]*domain.OAuthClient)
	seedDeviceClient(t, clientRepo, true)
	resp, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: testTenantID, ClientID: "dev-client",
		Scope: []string{"read", "admin-everything"},
	})
	if err != nil {
		t.Fatalf("enabled client must pass: %v", err)
	}
	_ = svc2
	// find the stored entry and check the clamped scope
	deviceCodeMu.RLock()
	var stored []string
	for _, info := range deviceCodeStore {
		if info.ClientID == "dev-client" {
			stored = info.Scope
		}
	}
	deviceCodeMu.RUnlock()
	if len(stored) != 1 || stored[0] != "read" {
		t.Fatalf("scope must clamp to registered set, got %v (#413)", stored)
	}
	_ = resp
}

// (#413 R214) the issued device token carries client_id + scope claims.
func TestDeviceToken_Claims(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	user := uuid.New()
	tok, _, err := svc.issueDeviceAccessToken(testTenantID, user, "dev-client", []string{"read", "write"})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	claims, err := svc.ParseAccessToken(tok)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cid, _ := claims["client_id"].(string); cid != "dev-client" {
		t.Fatalf("token must carry client_id, got %v (#413)", claims["client_id"])
	}
	if sc, _ := claims["scope"].(string); sc != "read write" {
		t.Fatalf("token must carry scope, got %v (#413)", claims["scope"])
	}
}

// seedDeviceClientID registers an enabled public device client under an
// arbitrary ID (#413 R214): initiation validates clients now.
func seedDeviceClientID(t *testing.T, repo *mockClientRepo, clientID string) {
	t.Helper()
	if err := repo.CreateClient(context.Background(), &domain.OAuthClient{
		ClientID: clientID, TenantID: testTenantID, Type: domain.ClientTypePublic,
		GrantTypes: []string{"urn:ietf:params:oauth:grant-type:device_code"},
		Scopes:     []string{"openid", "read", "profile"}, Enabled: true,
	}); err != nil {
		t.Fatalf("seed %s: %v", clientID, err)
	}
}
