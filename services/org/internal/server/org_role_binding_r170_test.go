package httpserver

// (#360 R170) regressions: (1) DELETE of ANOTHER org's binding must 404
// WITHOUT destroying the record (old LoadAndDelete-before-check destroyed
// it); (2) POST with non-UUID user_id/role_id must 400 (phantom records).
// (#578 R27) re-anchored on the OrgRoleBindingStore seam: the SQL-shaped
// predicate (id AND tenant AND org) carries the same guarantee.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOrgRoleBinding_DeleteCrossOrgPreservesRecord(t *testing.T) {
	s := roleBindingServer94(t)
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	myOrg := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	otherOrg := uuid.MustParse("00000000-0000-0000-0000-000000000099")

	// Seed one binding under the OTHER org directly in the store.
	store := newRoleBindingMemStore()
	s.SetRoleBindingStore(store)
	b := &OrgRoleBinding{
		ID:        "6f1c2d3e-4b5a-6c7d-8e9f-001122334455",
		OrgID:     otherOrg.String(),
		UserID:    "22222222-2222-2222-2222-222222222222",
		RoleID:    "33333333-3333-3333-3333-333333333333",
		CreatedAt: time.Now().UTC(),
	}
	store.seedDirect(tenant, otherOrg, b)

	// DELETE it via MY org's path (admin scope, my org in URL).
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/organizations/"+myOrg.String()+"/role-bindings?binding_id=6f1c2d3e-4b5a-6c7d-8e9f-001122334455", nil)
	req.Header.Set("X-Tenant-ID", tenant.String())
	req.Header.Set("X-Scopes", "tenant:admin")
	rr := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-org delete must 404, got %d", rr.Code)
	}
	left, err := store.List(req.Context(), tenant, otherOrg, "", "")
	if err != nil || len(left) != 1 {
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
