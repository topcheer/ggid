package service

// (#850 R57) the per-client cap check used to run in its own critical
// section, bracketing the GetClientByID DB round-trip - N concurrent
// CreateDeviceAuthorization calls all saw active<10 and all wrote, blowing
// the cap. The check and the store write are now one critical section; this
// pins the sequential-visible half (the 11th concurrent-looking request for
// the same client is rejected).

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDeviceAuthorization_PerClientCap_R850(t *testing.T) {
	dcRepo := newMockClientRepo()
	svc := NewOAuthService(dcRepo, newMockCodeRepo(), &mockTokenRepo{}, newMockKeyProvider(), "https://test.ggid.dev")
	seedDeviceClientID(t, dcRepo, "cap-client")
	clientTenant := testTenantID
	if clientTenant == uuid.Nil {
		clientTenant = uuid.New()
	}

	// Fill the per-client budget (cap = 10 within the 1h counting window).
	for i := 0; i < 10; i++ {
		resp, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
			TenantID: clientTenant,
			ClientID: "cap-client",
			Scope:    []string{"openid"},
		})
		if err != nil {
			t.Fatalf("create %d must succeed, got: %v", i+1, err)
		}
		if resp.DeviceCode == "" {
			t.Fatalf("create %d returned empty device code", i+1)
		}
	}

	// The 11th must be rejected by the same-lock count check.
	_, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: clientTenant,
		ClientID: "cap-client",
		Scope:    []string{"openid"},
	})
	if err == nil || !strings.Contains(err.Error(), "too many pending device authorization") {
		t.Fatalf("11th create for same client must hit the per-client cap, got: %v", err)
	}

	// A different client is unaffected (cap is per-client).
	if _, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: clientTenant,
		ClientID: "test-client",
		Scope:    []string{"openid"},
	}); err != nil {
		seedDeviceClientID(t, dcRepo, "test-client")
		if _, err2 := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
			TenantID: clientTenant,
			ClientID: "test-client",
		}); err2 != nil {
			t.Fatalf("other client must be unaffected by cap, got: %v / %v", err, err2)
		}
	}
}
