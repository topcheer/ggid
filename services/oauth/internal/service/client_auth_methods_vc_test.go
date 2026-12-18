package service

import (
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// VirtualCourt fix: auth_methods must be settable at creation and survive the
// admin update path. Before the fix neither the create handler nor
// ClientMetadataUpdate carried the field, so the hosted login page always fell
// back to the password-only tab.
func TestClient_AuthMethods_CreateAndUpdate(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	created, err := svc.CreateClient(testCtx(), &CreateClientInput{
		TenantID:      testTenantID,
		Name:          "VirtualCourt iOS",
		Type:          domain.ClientTypePublic,
		GrantTypes:    []string{"authorization_code", "refresh_token"},
		ResponseTypes: []string{"code"},
		RedirectURIs:  []string{"com.virtualcourt.app:/oauth2redirect"},
		AuthMethods:   []string{"password", "email_otp"},
	})
	if err != nil {
		t.Fatalf("CreateClient: %v", err)
	}
	assertVCAuthMethods(t, "created", created.Client.GetAuthMethods(), []string{"password", "email_otp"})

	// A partial update that does not mention auth_methods leaves them alone.
	newName := "VirtualCourt iOS (renamed)"
	updated, err := svc.UpdateClientMetadata(testCtx(), created.Client.ClientID, &ClientMetadataUpdate{Name: &newName})
	if err != nil {
		t.Fatalf("UpdateClientMetadata (partial): %v", err)
	}
	assertVCAuthMethods(t, "after partial update", updated.GetAuthMethods(), []string{"password", "email_otp"})

	// An explicit update replaces the set.
	updated, err = svc.UpdateClientMetadata(testCtx(), created.Client.ClientID, &ClientMetadataUpdate{AuthMethods: []string{"passkey"}})
	if err != nil {
		t.Fatalf("UpdateClientMetadata (auth_methods): %v", err)
	}
	assertVCAuthMethods(t, "after explicit update", updated.GetAuthMethods(), []string{"passkey"})
}

func TestClient_AuthMethods_EmptyFallsBackToPassword(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	created, err := svc.CreateClient(testCtx(), &CreateClientInput{
		TenantID:      testTenantID,
		Name:          "Legacy",
		Type:          domain.ClientTypeConfidential,
		GrantTypes:    []string{"authorization_code"},
		ResponseTypes: []string{"code"},
		RedirectURIs:  []string{"https://app.example.com/cb"},
	})
	if err != nil {
		t.Fatalf("CreateClient: %v", err)
	}
	assertVCAuthMethods(t, "default", created.Client.GetAuthMethods(), []string{"password"})
}

func assertVCAuthMethods(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: got %v, want %v", label, got, want)
		}
	}
}
