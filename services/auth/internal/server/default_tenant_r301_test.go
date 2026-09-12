package server

import (
	"testing"

	"github.com/google/uuid"
)

// (#517 R301) defaultAuthTenantID now honors the canonical
// GGID_DEFAULT_TENANT_ID (the gateway-documented name that used to be a
// dead knob here), keeps both legacy names as fallback, and stays Nil on
// unset/garbage.
func TestDefaultAuthTenantID_R301(t *testing.T) {
	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", "")
	t.Setenv("DEFAULT_TENANT_ID", "")
	if id := defaultAuthTenantID(); id != uuid.Nil {
		t.Fatalf("unset must be Nil, got %s (#517 R301)", id)
	}

	want := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	t.Setenv("GGID_DEFAULT_TENANT_ID", want.String())
	if id := defaultAuthTenantID(); id != want {
		t.Fatalf("canonical name must resolve, got %s want %s (#517 R301)", id, want)
	}

	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", want.String())
	if id := defaultAuthTenantID(); id != want {
		t.Fatalf("legacy GGID_TENANT_ID fallback broken, got %s (#517 R301)", id)
	}

	t.Setenv("GGID_TENANT_ID", "not-a-uuid")
	if id := defaultAuthTenantID(); id != uuid.Nil {
		t.Fatalf("garbage must stay Nil, got %s (#517 R301)", id)
	}
}
