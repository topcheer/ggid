package service

// (#994 R71) pins the whitespace-injection gate on role keys: a key like
// "editor platform:admin" passes the exact-match reserved-word gate
// (TrimSpace + whole-string compare) and the comma gate, but role keys are
// joined into the whitespace-separated JWT scope claim at oauth mint time
// and the gateway splits that claim with strings.Fields - the embedded
// token becomes a discrete "platform:admin" scope = tenant admin ->
// platform admin escalation. Creation must reject keys outside the
// scope-token charset.

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestIsValidRoleKeyToken_r994(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"editor", true},
		{"custom:manager", true},
		{"platform:admin", true}, // legitimate seed key; assignment is the governed path
		{"finance_manager", true},
		{"aud-1.2", true},
		{"editor platform:admin", false}, // THE injection vector
		{"editor\tplatform:admin", false},
		{" x", false},
		{"x ", false},
		{"editor,platform:admin", false}, // also caught by comma gate; charset double-covers
		{"编辑", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsValidRoleKeyToken(c.key); got != c.want {
			t.Errorf("IsValidRoleKeyToken(%q) = %v, want %v", c.key, got, c.want)
		}
	}
}

// Canonical for BOTH REST and gRPC: the service-layer CreateRole gate must
// fire before any repo interaction.
func TestCreateRole_WhitespaceKeyInjectionBlocked_r994(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{"space-injected platform:admin", "editor platform:admin"},
		{"tab-injected tenant:admin", "auditor\ttenant:admin"},
		{"trailing space", "editor "},
		{"leading space", " editor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
			role, err := svc.CreateRole(context.Background(), uuid.New(), tt.key, "Lookalike", "desc", nil)
			if err == nil {
				t.Fatalf("key %q: expected rejection, got role %+v (pre-fix: passed reserved-word exact match + comma gate)", tt.key, role)
			}
			if !strings.Contains(err.Error(), "role key must contain") {
				t.Errorf("key %q: error should explain charset gate, got: %v", tt.key, err)
			}
		})
	}
}

// Clean keys must keep flowing: the charset gate must not over-block
// legitimate custom roles (regression guard for the fix itself).
func TestCreateRole_CleanKeyStillAllowed_r994(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	role, err := svc.CreateRole(context.Background(), uuid.New(), "custom:manager", "Manager", "desc", nil)
	if err != nil {
		t.Fatalf("clean key rejected: %v", err)
	}
	if role == nil || role.Key != "custom:manager" {
		t.Fatalf("expected created role with key custom:manager, got %+v", role)
	}
}
