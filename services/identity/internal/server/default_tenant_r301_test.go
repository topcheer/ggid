package server

import (
	"testing"

	"github.com/google/uuid"
)

// (#517 R301) defaultTenantID now honors the canonical
// GGID_DEFAULT_TENANT_ID, keeps both legacy names as fallback, and stays
// Nil on unset/garbage (never a hardcoded tenant UUID).
func TestDefaultIdentityTenantID_R301(t *testing.T) {
	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", "")
	t.Setenv("DEFAULT_TENANT_ID", "")
	if id := defaultTenantID(); id != uuid.Nil {
		t.Fatalf("unset must be Nil, got %s (#517 R301)", id)
	}

	want := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	t.Setenv("GGID_DEFAULT_TENANT_ID", want.String())
	if id := defaultTenantID(); id != want {
		t.Fatalf("canonical name must resolve, got %s want %s (#517 R301)", id, want)
	}

	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("DEFAULT_TENANT_ID", want.String())
	if id := defaultTenantID(); id != want {
		t.Fatalf("legacy DEFAULT_TENANT_ID fallback broken, got %s (#517 R301)", id)
	}

	t.Setenv("DEFAULT_TENANT_ID", "garbage")
	if id := defaultTenantID(); id != uuid.Nil {
		t.Fatalf("garbage must stay Nil, got %s (#517 R301)", id)
	}
}
