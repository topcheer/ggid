package httpserver

// (#575 F1/F2 R28) assign-role pins:
// F1 - privilege-based instance-level gate: a Nil-tenant SystemRole with a
//      custom Key (not in the 4-key denylist) must still 403 for a
//      tenant:admin assigner; the denylist was the only protection since
//      role_service.go skips TenantID==uuid.Nil in the tenant check.
// F2 - target-user tenant validation: user_id from another tenant 404s
//      before any user_roles row is written.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

type f575RoleRepo struct {
	service.RoleRepo
	role *domain.Role
}

func (f *f575RoleRepo) GetByID(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*domain.Role, error) {
	return f.role, nil
}

type f575UserRoleRepo struct {
	service.UserRoleRepo
	assigns int
}

func (f *f575UserRoleRepo) Assign(_ context.Context, _ *domain.UserRole) error {
	f.assigns++
	return nil
}

type f575PolicyRepo struct {
	service.PolicyRepo
	userInTenant bool
}

func (f *f575PolicyRepo) PrincipalExistsInTenant(_ context.Context, _ uuid.UUID, _ domain.PrincipalType, _ uuid.UUID) (bool, error) {
	return f.userInTenant, nil
}

func new575Server(role *domain.Role, userInTenant bool) (*HTTPServer, *f575UserRoleRepo) {
	ur := &f575UserRoleRepo{}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, ur),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: userInTenant}),
		nil,
	)
	return s, ur
}

func assign575Req(t uuid.UUID, roleID, userID uuid.UUID) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/assign",
		strings.NewReader(`{"role_id":"`+roleID.String()+`","user_id":"`+userID.String()+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-Role", "tenant:admin")
	req.Header.Set("X-User-ID", uuid.New().String()) // never the target
	req.Header.Set("X-Tenant-ID", t.String())
	return req
}

func TestAssignRole_F1_NilTenantSystemRole403(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	// custom Key NOT in the 4-key denylist, but instance-level by privilege.
	role := &domain.Role{ID: roleID, Key: "custom:wide", SystemRole: true}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("Nil-tenant SystemRole must 403 even with custom Key, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no user_roles write may happen, got %d", ur.assigns)
	}
}

func TestAssignRole_F1_TenantScopedRoleStillAssignable(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusOK {
		t.Fatalf("tenant-scoped custom role must stay assignable, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 1 {
		t.Fatalf("expected exactly one assign, got %d", ur.assigns)
	}
}

func TestAssignRole_F2_TargetUserNotInTenant404(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, false) // user lives in another tenant

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant target user must 404, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("cross-tenant assign must not write user_roles, got %d", ur.assigns)
	}
}
