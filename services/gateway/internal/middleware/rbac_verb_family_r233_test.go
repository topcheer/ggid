package middleware

import (
	"testing"
)

// (#444 R233) the seed canon mints create/update/delete verbs, not a literal
// "write" - any mutating verb must satisfy the write requirement.
func TestHasPermissionForRoute_MutatingVerbSatisfiesWrite(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		perms  []string
		want   bool
	}{
		{"update verb grants PUT", "PUT", "/api/v1/users/123", []string{"users:update:tenant"}, true},
		{"create verb grants POST", "POST", "/api/v1/users", []string{"users:create:tenant"}, true},
		{"delete verb grants DELETE", "DELETE", "/api/v1/users/123", []string{"users:delete:all"}, true},
		{"literal write still works", "PUT", "/api/v1/users/123", []string{"users:write"}, true},
		{"admin key grants all", "DELETE", "/api/v1/users/123", []string{"users:admin"}, true},
		{"read verb does NOT grant write", "PUT", "/api/v1/users/123", []string{"users:read:tenant"}, false},
		{"wrong resource does not grant", "PUT", "/api/v1/users/123", []string{"roles:update:tenant"}, false},
		{"case-insensitive", "PUT", "/api/v1/users/123", []string{"Users:Update:Tenant"}, true},
		{"GET still needs read", "GET", "/api/v1/users", []string{"users:update:tenant"}, false},
	}
	for _, tc := range cases {
		if got := HasPermissionForRoute(tc.path, tc.method, tc.perms); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// (#446 R234) purpose-minted special verbs authorize their own routes only.
func TestHasPermissionForRoute_SpecialVerbs(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		perms  []string
		want   bool
	}{
		{"freeze perm grants freeze route", "POST", "/api/v1/users/123/freeze", []string{"users:freeze:tenant"}, true},
		{"freeze perm grants unfreeze route", "POST", "/api/v1/users/123/unfreeze", []string{"users:freeze:tenant"}, true},
		{"freeze perm does NOT grant generic PUT", "PUT", "/api/v1/users/123", []string{"users:freeze:tenant"}, false},
		{"freeze perm does NOT grant DELETE", "DELETE", "/api/v1/users/123", []string{"users:freeze:tenant"}, false},
		{"export perm does NOT grant DELETE (no escalation)", "DELETE", "/api/v1/users/123", []string{"users:export:tenant"}, false},
		{"export perm grants export route", "POST", "/api/v1/users/export", []string{"users:export:tenant"}, true},
		{"generic update still grants freeze route", "POST", "/api/v1/users/123/freeze", []string{"users:update:tenant"}, true},
		{"reset_password grants its route", "POST", "/api/v1/users/123/reset-password", []string{"users:reset_password:tenant"}, true},
		{"wrong resource special verb does not grant", "POST", "/api/v1/users/123/freeze", []string{"roles:freeze:tenant"}, false},
	}
	for _, tc := range cases {
		if got := HasPermissionForRoute(tc.path, tc.method, tc.perms); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
