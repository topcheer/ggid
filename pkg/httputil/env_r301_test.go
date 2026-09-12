package httputil

import "testing"

// (#517 R301) the canonical GGID_DEFAULT_TENANT_ID must win over the
// legacy names; each legacy name still resolves (with a one-time
// deprecation log); nothing set resolves to "".
func TestDefaultTenantIDFromEnv_R301(t *testing.T) {
	t.Setenv("GGID_DEFAULT_TENANT_ID", "")
	t.Setenv("GGID_TENANT_ID", "")
	t.Setenv("DEFAULT_TENANT_ID", "")
	if got := DefaultTenantIDFromEnv(); got != "" {
		t.Fatalf("nothing set must be empty, got %q (#517 R301)", got)
	}

	t.Setenv("DEFAULT_TENANT_ID", "legacy-2")
	if got := DefaultTenantIDFromEnv(); got != "legacy-2" {
		t.Fatalf("DEFAULT_TENANT_ID fallback broken, got %q (#517 R301)", got)
	}
	t.Setenv("GGID_TENANT_ID", "legacy-1")
	if got := DefaultTenantIDFromEnv(); got != "legacy-1" {
		t.Fatalf("GGID_TENANT_ID must beat DEFAULT_TENANT_ID, got %q (#517 R301)", got)
	}
	t.Setenv("GGID_DEFAULT_TENANT_ID", "canonical")
	if got := DefaultTenantIDFromEnv(); got != "canonical" {
		t.Fatalf("canonical must beat both legacy names, got %q (#517 R301)", got)
	}
}
