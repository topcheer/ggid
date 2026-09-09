package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// (#452 R244) the combined login-context path MUST keep the privilege
// filter: platform-reserved role names from non-platform tenants are
// dropped before any scope is minted, and the whole-filtered case falls
// back to baseline. This pins the extraction of rolePairsToScopes.
func TestRolePairsToScopes_PlatformReservedFilterKept(t *testing.T) {
	tenantA := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	user := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	scopes := rolePairsToScopes(tenantA, user, []RolePair{
		{RoleID: "r1", RoleName: "platform:admin"}, // must drop (reserved, non-platform tenant)
		{RoleID: "r2", RoleName: "auditor"},        // must keep
		{RoleID: "r3", RoleName: ""},               // key falls back to RoleID
	})
	found := map[string]bool{}
	for _, s := range scopes {
		found[s] = true
	}
	if found["platform:admin"] {
		t.Fatal("privilege regression: platform:admin minted from a non-platform tenant role")
	}
	if !found["auditor"] || !found["r3"] {
		t.Fatalf("expected auditor + r3 fallback, got %v", scopes)
	}
	// all-filtered -> baseline fallback
	all := rolePairsToScopes(tenantA, user, []RolePair{{RoleName: "tenant:admin"}})
	if len(all) != 1 || all[0] != "user" {
		t.Fatalf("all-filtered must fall back to [user], got %v", all)
	}
}

// (#452 R244) client decodes the combined response; errors surface to the
// caller (degradation is decided at ONE point upstream).
func TestGetUserLoginContext_Decode(t *testing.T) {
	tenantID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	userID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/users/"+userID.String()+"/login-context" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("X-Tenant-ID") != tenantID.String() {
			t.Errorf("missing tenant header")
		}
		json.NewEncoder(w).Encode(map[string]any{
			"id": userID, "username": "u", "email": "u@x", "status": "active",
			"display_name": "U", "email_verified": true,
			"roles":       []map[string]any{{"role_id": "r1", "role_name": "auditor"}},
			"permissions": []map[string]any{{"key": "users:read"}, {"key": "users:read"}},
		})
	}))
	defer srv.Close()
	c := &HTTPIdentityClient{baseURL: srv.URL, client: srv.Client()}
	lc, err := c.GetUserLoginContext(context.Background(), tenantID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(lc.Roles) != 1 || lc.Roles[0].RoleName != "auditor" {
		t.Fatalf("roles decode: %+v", lc.Roles)
	}
	if len(lc.Permissions) != 2 || lc.Permissions[0].Key != "users:read" {
		t.Fatalf("perms decode: %+v", lc.Permissions)
	}
	// non-200 surfaces an error (no silent degradation here)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv2.Close()
	c2 := &HTTPIdentityClient{baseURL: srv2.URL, client: srv2.Client()}
	if _, err := c2.GetUserLoginContext(context.Background(), tenantID, userID); err == nil {
		t.Fatal("non-200 must surface an error")
	}
}
