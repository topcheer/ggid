package service

// (#72 R34) Regression: DCR scope filter must reject colon-namespaced RBAC
// permission keys (users:write etc.) while keeping generic OAuth scopes.

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/tenant"
)

func TestDynamicClientRegister_ScopeAllowlist(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})

	resp, err := svc.DynamicClientRegister(ctx, &DynamicRegistrationRequest{
		ClientName: "allowlist-test",
		GrantTypes: []string{"client_credentials"},
		Scope:      "read write openid users:write webhooks:manage policies:write scim:write api:read",
	})
	if err != nil {
		t.Fatalf("register failed: %v", err)
	}

	for _, banned := range []string{"users:write", "webhooks:manage", "policies:write", "scim:write"} {
		if containsScope(resp.Scope, banned) {
			t.Errorf("RBAC permission key %q survived the DCR scope filter (got %q)", banned, resp.Scope)
		}
	}
	for _, want := range []string{"read", "write", "openid", "api:read"} {
		if !containsScope(resp.Scope, want) {
			t.Errorf("legitimate scope %q was stripped (got %q)", want, resp.Scope)
		}
	}
}

func containsScope(space, want string) bool {
	for _, s := range strings.Fields(space) {
		if s == want {
			return true
		}
	}
	return false
}
