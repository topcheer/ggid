package tools

// (#882 R74) pins: webhook tools must carry the webhooks resource-family
// scopes (canon route_permissions.go:87 / permissions.go:149), not the
// users family - and FilterByScopes must expose them accordingly.

import (
	"context"
	"testing"
)

func TestWebhookTools_ResourceFamilyScopes_R882(t *testing.T) {
	r := NewRegistry()
	tools := r.All()

	want := map[string]string{
		"list_webhooks":  "webhooks:read",
		"create_webhook": "webhooks:create",
		"delete_webhook": "webhooks:delete",
	}
	found := map[string][]string{}
	for _, tl := range tools {
		if _, ok := want[tl.Name]; ok {
			found[tl.Name] = tl.RequiredScopes
		}
	}
	if len(found) != len(want) {
		t.Fatalf("expected %d webhook tools, found %d", len(want), len(found))
	}
	for name, sc := range want {
		got := found[name]
		if len(got) != 1 || got[0] != sc {
			t.Errorf("%s must require [%s], got %v", name, sc, got)
		}
	}

	// Filtering: a webhooks:read-only caller sees ONLY list_webhooks.
	visible := map[string]bool{}
	for _, tl := range r.FilterByScopes([]string{"webhooks:read"}) {
		visible[tl.Name] = true
	}
	if !visible["list_webhooks"] {
		t.Error("webhooks:read must unlock list_webhooks")
	}
	if visible["create_webhook"] || visible["delete_webhook"] {
		t.Error("webhooks:read must NOT unlock create/delete_webhook")
	}

	// A users-family token must NOT see any webhook tool anymore.
	for _, tl := range r.FilterByScopes([]string{"users:read", "users:write"}) {
		if _, ok := want[tl.Name]; ok {
			t.Errorf("users family must not unlock %s anymore", tl.Name)
		}
	}
}

var _ = context.Background
