package httpserver

// (#657 R53) role_id shape gate: uuid or rbac slug only.

import "testing"

func TestIsValidRoleID(t *testing.T) {
	ok := []string{
		"11111111-1111-1111-1111-111111111111",
		"role:admin",
		"policy.write",
		"org_admin-1",
	}
	for _, s := range ok {
		if !isValidRoleID(s) {
			t.Errorf("valid role id rejected: %q", s)
		}
	}
	bad := []string{
		"", "has space", "path/fragment", "sql';--", "meta\nchar",
	}
	for _, s := range bad {
		if isValidRoleID(s) {
			t.Errorf("invalid role id accepted: %q", s)
		}
	}
}
