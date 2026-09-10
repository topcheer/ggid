package middleware

import "testing"

// (#463 R260) the API-key branch's inline loop was case-SENSITIVE while the
// JWT helpers normalize - the same token could get mixed verdicts. The
// exported canonical wrappers now serve both branches.
func TestScopeMatchers_CaseNormalization(t *testing.T) {
	if !HasAdminScope([]string{"PLATFORM:ADMIN"}) {
		t.Error("HasAdminScope must normalize case (JWT helpers always did)")
	}
	if !HasAdminScope([]string{"Tenant:Admin"}) {
		t.Error("HasAdminScope must accept mixed-case tenant:admin")
	}
	if HasAdminScope([]string{"platform:administer"}) {
		t.Error("prefix must not match")
	}
	if !HasPlatformAdminScope([]string{"Platform:Admin"}) {
		t.Error("HasPlatformAdminScope must normalize case")
	}
	if HasPlatformAdminScope([]string{"TENANT:ADMIN"}) {
		t.Error("tenant scope must not satisfy platform-only gate")
	}
}
