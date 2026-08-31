package service

// (#78 R36) Regression: every name/key that confers admin_rows in
// deploy/migrations/042_dynamic_rbac_seeds.sql must be rejected by
// CreateRole/UpdateRole - the gateway matches the JWT roles claim on name
// OR key and a dynamic allow short-circuits the static admin-scope gate.

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestRoleService_ReservedNames042Sync(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})

	// The exact identifiers 042 admin_rows grants 11-prefix admin CRUD to.
	for _, key := range []string{"admin", "platform:admin", "tenant:admin"} {
		if _, err := svc.CreateRole(context.Background(), uuid.Nil, key, "Harmless", "d", nil); err == nil {
			t.Errorf("reserved key %q accepted by CreateRole - 042 admin_rows laundering vector", key)
		}
	}
	for _, name := range []string{
		"Administrator", "Platform Administrator", "Tenant Administrator",
		"platform admin", "super admin", "system admin", "tenant:admin",
	} {
		if _, err := svc.CreateRole(context.Background(), uuid.Nil, "helpdesk_lvl2", name, "d", nil); err == nil {
			t.Errorf("reserved name %q accepted by CreateRole (with harmless key) - 042 admin_rows laundering vector", name)
		}
	}

	// Rename path must enforce the same list (sa-45: all 042 names, not one).
	role, err := svc.CreateRole(context.Background(), uuid.Nil, "helpdesk", "Helpdesk", "d", nil)
	if err != nil {
		t.Fatalf("baseline create: %v", err)
	}
	for _, badName := range []string{
		"Administrator", "Platform Administrator", "Tenant Administrator",
		"platform admin", "super admin", "system admin",
	} {
		if _, err := svc.UpdateRole(context.Background(), role.ID, &badName, nil, nil); err == nil {
			t.Errorf("reserved name %q accepted by UpdateRole rename path", badName)
		}
	}

	// Non-reserved names/keys still work.
	if _, err := svc.CreateRole(context.Background(), uuid.Nil, "support", "Support Tier 2", "d", nil); err != nil {
		t.Errorf("legitimate role rejected: %v", err)
	}
}
