package server

// (R490) sbHasAdminScope must be case-insensitive like the gateway's scope
// helpers (#463 family): a "Tenant:Admin" scope previously rendered opposite
// verdicts at the two layers (gateway allow, in-service deny).

import "testing"

func TestSbHasAdminScope_CaseInsensitive_R490(t *testing.T) {
	cases := map[string]bool{
		"tenant:admin":               true,
		"Tenant:Admin":               true,
		"PLATFORM:ADMIN":             true,
		"  platform:admin  ":         true, // TrimSpace preserved
		"profile,tenant:admin,write": true, // comma list member
		"profile":                    false,
		"tenantadmin":                false,
		"":                           false,
	}
	for scopes, want := range cases {
		if got := sbHasAdminScope(scopes); got != want {
			t.Errorf("sbHasAdminScope(%q) = %v, want %v", scopes, got, want)
		}
	}
	// (R490 followup, sa-77) same-family members closed out with #743:
	// sbHasPlatformAdminScope and sbScopeListed must be case-insensitive too.
	if !sbHasPlatformAdminScope("Platform:Admin") || !sbHasPlatformAdminScope("platform:admin") {
		t.Error("sbHasPlatformAdminScope must be case-insensitive")
	}
	if sbHasPlatformAdminScope("Tenant:Admin") {
		t.Error("sbHasPlatformAdminScope must not match tenant:admin")
	}
	if !sbScopeListed("profile, System:Config ,write", "system:config") {
		t.Error("sbScopeListed must match case-insensitively on both sides")
	}
	if sbScopeListed("profile,write", "system:config") {
		t.Error("sbScopeListed must not match absent scope")
	}
}
