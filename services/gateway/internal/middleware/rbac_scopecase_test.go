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

// (#761 R497) /api/v1/soar/ is a bare alias for admin CRUD (delegates to
// ITDR playbooks handlers); it must sit in the admin gate like its original
// /api/v1/audit/ mount and the SoD bare-alias precedent.
func TestIsAdminOnlyPath_SoarAlias(t *testing.T) {
	for _, p := range []string{"/api/v1/soar/playbooks", "/api/v1/soar/playbooks/x/test", "/api/v1/soar/executions"} {
		if !IsAdminOnlyPath(p) {
			t.Errorf("IsAdminOnlyPath(%q) = false, want true", p)
		}
	}
	// risk/evaluate stays any-auth (conditional-access family) - deliberately NOT in the table
	if IsAdminOnlyPath("/api/v1/risk/evaluate") {
		t.Error("IsAdminOnlyPath(/api/v1/risk/evaluate) = true, want false (any-auth by design, #760 in-service gate covers mutations)")
	}
}
