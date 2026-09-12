package service

import (
	"context"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"

	"github.com/ggid/ggid/services/policy/internal/domain"
)

// (#540 B4 R313) ListUserRoles used to issue one GetByID per user role (N+1);
// it now batches a single GetByIDs membership query. This companion pins the
// skip-not-error semantics: cross-tenant roles are silently filtered (no
// error) and unknown ids skip too - exactly the old loop's behavior.
func TestListUserRoles_BatchedSkipSemantics_R313(t *testing.T) {
	tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	other := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	rA := uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001")
	rB := uuid.MustParse("bbbbbbbb-0000-0000-0000-000000000002") // cross-tenant
	rC := uuid.MustParse("cccccccc-0000-0000-0000-000000000003") // unknown id
	u := uuid.MustParse("99999999-9999-9999-9999-999999999999")

	roleRepo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		rA: {ID: rA, TenantID: tid},
		rB: {ID: rB, TenantID: other},
	}}
	userRoleRepo := &mockUserRoleRepo{assignments: []*domain.UserRole{
		{UserID: u, RoleID: rA},
		{UserID: u, RoleID: rB},
		{UserID: u, RoleID: rC},
	}}

	svc := NewRoleService(roleRepo, nil, userRoleRepo)
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: tid})

	got, err := svc.ListUserRoles(ctx, u)
	if err != nil {
		t.Fatalf("ListUserRoles: %v", err)
	}
	if len(got) != 1 || got[0].RoleID != rA {
		t.Fatalf("expected only in-tenant role (skip semantics), got %d roles (#540 B4 R313)", len(got))
	}
}
