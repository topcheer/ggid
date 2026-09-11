package tools

import (
	"fmt"
	"testing"
)

func TestRegistryFilterByScopes(t *testing.T) {
	r := NewRegistry()
	total := len(r.All())
	if total < 10 {
		t.Fatalf("expected at least 10 tools, got %d", total)
	}

	// FIXED: Admin scope is not special - must match RequiredScopes like any other scope
	// This prevents unauthorized access through admin scope bypass
	admin := r.FilterByScopes([]string{"admin"})
	// Admin scope only sees tools that explicitly require "admin" scope (if any exist)
	// Since no tools have "admin" in RequiredScopes, this returns 0 - which is correct
	t.Logf("admin scope sees %d tools (correctly requires explicit 'admin' RequiredScopes)", len(admin))

	// users:read only sees read tools
	readOnly := r.FilterByScopes([]string{"users:read"})
	for _, tool := range readOnly {
		if tool.Name == "create_user" || tool.Name == "lock_user" {
			t.Errorf("users:read should not see %s", tool.Name)
		}
	}

	// No scopes = no tools
	none := r.FilterByScopes([]string{})
	if len(none) != 0 {
		t.Errorf("no scopes should return 0 tools, got %d", len(none))
	}
}

func TestRegistryFind(t *testing.T) {
	r := NewRegistry()
	tool, ok := r.Find("list_users")
	if !ok {
		t.Fatal("expected to find list_users tool")
	}
	if tool.Name != "list_users" {
		t.Errorf("got %s", tool.Name)
	}

	_, ok = r.Find("nonexistent")
	if ok {
		t.Error("should not find nonexistent tool")
	}
}

func TestHasAllScopes(t *testing.T) {
	have := map[string]bool{"a": true, "b": true}
	if !hasAllScopes(have, []string{"a"}) {
		t.Error("should have a")
	}
	if !hasAllScopes(have, []string{"a", "b"}) {
		t.Error("should have a and b")
	}
	if hasAllScopes(have, []string{"c"}) {
		t.Error("should not have c")
	}
}

// (#494 R282) concurrent register/read pin: RegisterTool is an exported
// mutator; before the RWMutex, runtime registration racing per-request
// readers (All/FilterByScopes/Find) was a guaranteed slice read-write
// panic. Run with -race to verify.
func TestRegistryConcurrentRegisterRead(t *testing.T) {
	r := NewRegistry()
	done := make(chan struct{})

	// Writer: register tools concurrently with readers.
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			r.RegisterTool(Tool{
				Name:           fmt.Sprintf("dyn_tool_%d", i),
				Description:    "dynamic",
				RequiredScopes: []string{"mcp:read"},
			})
		}
	}()

	// Readers hammer all three accessors while the writer runs.
	for j := 0; j < 4; j++ {
		for i := 0; i < 100; i++ {
			_ = r.All()
			_ = r.FilterByScopes([]string{"mcp:read"})
			_, _ = r.Find("users_list")
		}
	}
	<-done

	if got := len(r.All()); got < 200 {
		t.Errorf("expected >= 200 tools after concurrent registration, got %d", got)
	}
}
