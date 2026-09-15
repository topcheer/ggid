package server

// (#749 R492) callerHasScope must be case-insensitive like the canonical
// hasAuthScope (EqualFold) and the gateway ToLower family (#463/#743).

import "testing"

func TestCallerHasScope_CaseInsensitive_R492(t *testing.T) {
	cases := []struct {
		scopes []string
		want   string
		ok     bool
	}{
		{[]string{"Users:Read"}, "users:read", true},
		{[]string{"users:read"}, "USERS:READ", true},
		{[]string{"users:*"}, "Users:Read", true}, // namespace wildcard, case-insensitive
		{[]string{"Users:*"}, "users:read", true}, // wildcard itself mixed-case
		{[]string{"*"}, "Anything:Else", true},    // global wildcard
		{[]string{"users:read"}, "users:write", false},
		{[]string{"orders:*"}, "users:read", false}, // wrong namespace
	}
	for _, c := range cases {
		if got := callerHasScope(c.scopes, c.want); got != c.ok {
			t.Errorf("callerHasScope(%v, %q) = %v, want %v", c.scopes, c.want, got, c.ok)
		}
	}
}
