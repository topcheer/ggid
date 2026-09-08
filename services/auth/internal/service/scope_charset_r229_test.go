package service

import "testing"

// (#440 R229) scope charset whitelist: comma-bearing role names must be
// dropped at mint time - they would split into multiple backend tokens.
func TestValidScopeToken(t *testing.T) {
	for _, s := range []string{"platform:admin", "tenant:admin", "users:read", "auditor", "role_1", "a-b"} {
		if !validScopeToken(s) {
			t.Fatalf("%q must be a valid scope token (#440)", s)
		}
	}
	for _, s := range []string{"auditor,platform:admin", "x admin", "Admin", "a;b", "a b c"} {
		if validScopeToken(s) {
			t.Fatalf("%q must be REJECTED (#440)", s)
		}
	}
}
