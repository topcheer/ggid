package service

// (R150) regression: the 7 RFC 7591 metadata fields must enforce length
// caps - an open-registration deployment must not park ~1MB metadata rows
// per unauthenticated registration (sa-315/317 P2 hardening).

import (
	"context"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"

	"github.com/google/uuid"
)

func TestDCR_MetadataFieldCaps(t *testing.T) {
	svc := &OAuthService{} // caps run before any repo touch
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.MustParse("11111111-2222-3333-4444-555555555555"), IsolationLevel: tenant.IsolationShared})
	req := &DynamicRegistrationRequest{
		ClientName:   "cap-test",
		RedirectURIs: []string{"https://example.com/cb"},
		SoftwareID:   strings.Repeat("s", 101),
	}
	_, err := svc.DynamicClientRegister(ctx, req)
	if err == nil {
		t.Fatal("software_id over 100 chars must be rejected")
	}
	if !strings.Contains(err.Error(), "software_id too long") {
		t.Fatalf("expected software_id cap error, got %v", err)
	}

	req.SoftwareID = "ok"
	req.LogoURI = "https://" + strings.Repeat("a", 2100) + ".example.com/x.png"
	if _, err := svc.DynamicClientRegister(ctx, req); err == nil || !strings.Contains(err.Error(), "logo_uri too long") {
		t.Fatalf("expected logo_uri cap error, got %v", err)
	}
}
