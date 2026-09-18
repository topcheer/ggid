package tools

// (#883 R75) pins: the six API-key / OAuth-client admin tools must carry
// their canon resource-family scopes (route_permissions.go:60-65,93-95 /
// permissions.go:117-121,157-159) - never the ghost scopes oauth:read /
// oauth:write, which do not exist in the permission universe.

import (
	"testing"
)

func TestResourceFamilyScopes_R883(t *testing.T) {
	r := NewRegistry()
	tools := r.All()

	want := map[string]string{
		"list_api_keys":       "api_keys:read",
		"create_api_key":      "api_keys:create",
		"delete_api_key":      "api_keys:delete",
		"list_oauth_clients":  "oauth_clients:read",
		"create_oauth_client": "oauth_clients:create",
		"delete_oauth_client": "oauth_clients:delete",
	}
	found := map[string][]string{}
	for _, tl := range tools {
		if _, ok := want[tl.Name]; ok {
			found[tl.Name] = tl.RequiredScopes
		}
	}
	if len(found) != len(want) {
		t.Fatalf("expected %d pinned tools, found %d", len(want), len(found))
	}
	for name, sc := range want {
		got := found[name]
		if len(got) != 1 || got[0] != sc {
			t.Errorf("%s must require [%s], got %v", name, sc, got)
		}
	}

	// Filtering: canon read scopes unlock exactly their own list tools.
	visible := map[string]bool{}
	for _, tl := range r.FilterByScopes([]string{"api_keys:read", "oauth_clients:read"}) {
		visible[tl.Name] = true
	}
	if !visible["list_api_keys"] || !visible["list_oauth_clients"] {
		t.Error("canon read scopes must unlock the two list tools")
	}
	for _, blocked := range []string{"create_api_key", "delete_api_key", "create_oauth_client", "delete_oauth_client"} {
		if visible[blocked] {
			t.Errorf("read scopes must NOT unlock %s", blocked)
		}
	}

	// Ghost scopes must unlock NONE of the six (regression: no tool may
	// depend on a scope that is absent from the permission universe).
	for _, tl := range r.FilterByScopes([]string{"oauth:read", "oauth:write"}) {
		if _, ok := want[tl.Name]; ok {
			t.Errorf("ghost scope oauth:read/write must not unlock %s anymore", tl.Name)
		}
	}
}
