package rbac

import "testing"

// (#444 R233) the two former 4-segment keys could never match their route
// triples under the 3-segment SplitN parser; the canonical 3-segment forms
// must match.
func TestThreeSegmentSeeds_MatchRouteTriples(t *testing.T) {
	if !HasPermission([]string{"settings:feature_flags:tenant"}, "settings", "feature_flags", "tenant") {
		t.Fatal("settings:feature_flags:tenant must satisfy (settings, feature_flags, tenant)")
	}
	if !HasPermission([]string{"security:posture:tenant"}, "security", "posture", "tenant") {
		t.Fatal("security:posture:tenant must satisfy (security, posture, tenant)")
	}
	// the old 4-segment forms must NOT match anything (dead keys, kept per
	// the dead-entries doctrine if still present in a DB)
	if HasPermission([]string{"settings:feature_flags:write:tenant"}, "settings", "feature_flags", "tenant") {
		t.Fatal("4-segment key must not match")
	}
}

// TestSystemAdminSeed_NoBypassClaim pins the honest description: system:admin
// is an aggregate marker, not a bypass literal.
func TestSystemAdminSeed_NoBypassClaim(t *testing.T) {
	for _, p := range SystemPermissions {
		if p.Key == "system:admin" {
			if p.Description == "Full system access (bypass all checks)" {
				t.Fatal("system:admin must not promise a bypass it does not have")
			}
			return
		}
	}
	t.Fatal("system:admin seed missing")
}
