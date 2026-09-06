package httpserver

// (#360 R170) regressions: (1) DELETE of ANOTHER org's binding must 404
// WITHOUT destroying the record (old LoadAndDelete-before-check destroyed
// it); (2) POST with non-UUID user_id/role_id must 400 (phantom records).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOrgRoleBinding_DeleteCrossOrgPreservesRecord(t *testing.T) {
	s := roleBindingServer94(t)
	tenant := "11111111-1111-1111-1111-111111111111"
	otherOrg := "00000000-0000-0000-0000-000000000099"

	// Seed one binding under the OTHER org directly in the global map.
	b := &OrgRoleBinding{
		ID: "seed-binding-1", OrgID: otherOrg,
		UserID:    "22222222-2222-2222-2222-222222222222",
		RoleID:    "33333333-3333-3333-3333-333333333333",
		CreatedAt: time.Now().UTC(),
	}
	orgRoleBindings.Store(b.ID, b)
	t.Cleanup(func() { orgRoleBindings.Delete(b.ID) })

	// DELETE it via MY org's path (admin scope, my org in URL).
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings?binding_id=seed-binding-1", nil)
	req.Header.Set("X-Tenant-ID", tenant)
	req.Header.Set("X-Scopes", "tenant:admin")
	rr := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-org delete must 404, got %d", rr.Code)
	}
	if _, ok := orgRoleBindings.Load("seed-binding-1"); !ok {
		t.Fatal("cross-org delete DESTROYED the other org's binding record (the #360 bug)")
	}
}

func TestOrgRoleBinding_PostRejectsNonUUID(t *testing.T) {
	s := roleBindingServer94(t)
	tenant := "11111111-1111-1111-1111-111111111111"
	cases := []struct {
		name string
		body string
	}{
		{"non-uuid user_id", `{"user_id":"not-a-uuid","role_id":"33333333-3333-3333-3333-333333333333"}`},
		{"non-uuid role_id", `{"user_id":"22222222-2222-2222-2222-222222222222","role_id":"zzz"}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost,
			"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings",
			strings.NewReader(tc.body))
		req.Header.Set("X-Tenant-ID", tenant)
		req.Header.Set("X-Scopes", "tenant:admin")
		rr := httptest.NewRecorder()
		s.handleOrgRoleBindings(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: must 400, got %d", tc.name, rr.Code)
		}
	}
}
