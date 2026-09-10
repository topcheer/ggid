package server

import "testing"

// (#463 R260) delegation/wiring gates now delegate to the canonical
// EqualFold matcher via hasAuthScopeIn - parsed-scope-list form.
func TestHasAuthScopeIn_EqualFold(t *testing.T) {
	if !hasAuthScopeIn([]string{"openid", "Tenant:Admin"}, "tenant:admin") {
		t.Error("mixed-case scope must match (EqualFold)")
	}
	if hasAuthScopeIn([]string{"openid", "notplatform:admin"}, "platform:admin") {
		t.Error("substring must not match")
	}
	if hasAuthScopeIn(nil, "platform:admin") {
		t.Error("empty list must not match")
	}
}
