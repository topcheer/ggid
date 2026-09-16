package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/tenant"
)

// (#798 R37) redirect_uris element length cap + response_types derivation.
func TestDCR_RedirectURILengthCap_R798(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	long := "https://example.com/cb?" + strings.Repeat("a", 3000)
	_, err := svc.DynamicClientRegister(ctx, &DynamicRegistrationRequest{
		ClientName:    "cap-test",
		GrantTypes:    []string{"authorization_code"},
		RedirectURIs:  []string{long},
		ResponseTypes: []string{"code"},
	})
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("expected redirect_uri too-long rejection, got: %v", err)
	}
}

func TestDCR_ResponseTypesDerived_R798(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})

	// garbage enum + non-derivable token are dropped, never persisted verbatim
	resp, err := svc.DynamicClientRegister(ctx, &DynamicRegistrationRequest{
		ClientName:    "derive-test",
		GrantTypes:    []string{"authorization_code", "refresh_token"},
		RedirectURIs:  []string{"https://example.com/cb"},
		ResponseTypes: []string{"code", "token", "foo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := clientRepo.clients[resp.ClientID]
	if !ok {
		t.Fatal("client not persisted")
	}
	for _, rt := range stored.ResponseTypes {
		if rt != "code" {
			t.Fatalf("expected only derivable response types persisted, got %v", stored.ResponseTypes)
		}
	}
}
