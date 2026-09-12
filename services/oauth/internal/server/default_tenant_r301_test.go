package server

import (
	"testing"

	"github.com/google/uuid"
)

// (#517 R301) defaultOAuthTenantID now honors the canonical
// GGID_DEFAULT_TENANT_ID (previously dead here - only the legacy names
// were read), keeps both legacy names as fallback, stays Nil on unset.
func TestDefaultOAuthTenantID_R301(t *testing.T) {
	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", "")
	t.Setenv("DEFAULT_TENANT_ID", "")
	if id := defaultOAuthTenantID(); id != uuid.Nil {
		t.Fatalf("unset must be Nil, got %s (#517 R301)", id)
	}

	want := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	t.Setenv("GGID_DEFAULT_TENANT_ID", want.String())
	if id := defaultOAuthTenantID(); id != want {
		t.Fatalf("canonical name must resolve, got %s want %s (#517 R301)", id, want)
	}

	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", want.String())
	if id := defaultOAuthTenantID(); id != want {
		t.Fatalf("legacy GGID_TENANT_ID fallback broken, got %s (#517 R301)", id)
	}
}
