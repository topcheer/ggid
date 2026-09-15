package service

// (R491 #744) scope comma-injection pins. A scope element carrying a comma
// survives the prefix blocklist, then gets Join(",")-serialized into
// X-Scopes where every downstream Split(",") gate re-splits it:
// "x,platform:admin" became a platform grant downstream while failing
// gateway checks. FilterSafeScopes must reject non-token characters at
// issuance; the gateway serialization boundary is the backstop.

import (
	"strings"
	"testing"
)

func TestFilterSafeScopes_CommaInjection_R491(t *testing.T) {
	got := FilterSafeScopes([]string{
		"users:read",
		"x,platform:admin", // comma smuggling - must be dropped
		"x,tenant:admin",
		"openid",
		"x,system:config",
	})
	for _, sc := range got {
		if strings.ContainsAny(sc, ", \t") {
			t.Errorf("FilterSafeScopes let unsafe scope %q through", sc)
		}
	}
	wantLen := 2 // users:read + openid
	if len(got) != wantLen {
		t.Errorf("FilterSafeScopes = %v, want %d elements (comma smugglers dropped)", got, wantLen)
	}
}

func TestIsValidScopeToken_R491(t *testing.T) {
	valid := []string{"users:read", "openid", "erp.orders:write.v2", "system-config_1"}
	for _, s := range valid {
		if !isValidScopeToken(s) {
			t.Errorf("isValidScopeToken(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"", "x,platform:admin", "a b", "a\tb", "a\nb", "scoped\"quote",
		"cr%C3%A9dit", "x;y", "x|y",
	}
	for _, s := range invalid {
		if isValidScopeToken(s) {
			t.Errorf("isValidScopeToken(%q) = true, want false", s)
		}
	}
}
