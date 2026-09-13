package httpserver

// (#94 R41) Regression: writing org role bindings (POST/DELETE) requires an
// admin scope - ownership alone previously let any tenant member assign org
// roles. Reuses the mockOrgRepo pattern from http_integration_test.go.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
)

func roleBindingServer94(t *testing.T) *HTTPServer {
	t.Helper()
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	orgID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	orgs := map[uuid.UUID]*domain.Organization{
		orgID: {ID: orgID, TenantID: tenant, Name: "org-1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}
	s := NewHTTPServer(
		service.NewOrgService(&mockOrgRepo{orgs: orgs}),
		service.NewDeptService(&mockDeptRepo{depts: make(map[uuid.UUID]*domain.Department)}),
		service.NewTeamService(&mockTeamRepo{teams: make(map[uuid.UUID]*domain.Team)}),
		service.NewMembershipService(&mockMemberRepo{members: make(map[uuid.UUID]*domain.Membership)}),
		service.NewTenantService(&mockTenantRepo{tenants: make(map[uuid.UUID]*domain.Tenant)}),
		"", // no NATS in tests (#543 W5 R314)
	)
	s.SetRoleBindingStore(newRoleBindingMemStore()) // (#578 R27) durable store seam test double
	return s
}

func TestOrgRoleBinding_WriteRequiresAdminScope(t *testing.T) {
	// Ownership passes via the seeded mock org; without an admin scope the
	// new gate must 403 before any binding is stored.
	seeded := roleBindingServer94(t)
	tenant := "11111111-1111-1111-1111-111111111111"

	cases := []struct {
		name   string
		method string
		scopes string
		want   int
	}{
		{"POST without scopes", http.MethodPost, "", http.StatusForbidden},
		{"POST ordinary scopes", http.MethodPost, "users:read", http.StatusForbidden},
		{"POST tenant:admin", http.MethodPost, "tenant:admin", http.StatusCreated},
		{"POST platform:admin", http.MethodPost, "platform:admin", http.StatusCreated},
		{"DELETE without scopes", http.MethodDelete, "", http.StatusForbidden},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, "/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings",
			strings.NewReader(`{"user_id":"22222222-2222-2222-2222-222222222222","role_id":"33333333-3333-3333-3333-333333333333"}`))
		req.Header.Set("X-Tenant-ID", tenant)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		seeded.handleOrgRoleBindings(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#94): %s", tc.name, rr.Code, tc.want, rr.Body.String())
		}
	}
}
