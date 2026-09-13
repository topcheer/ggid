package handler

// (#575 F1/F2 R28 sa-57) the registered gRPC AssignRole sibling had none of
// the HTTP path's gates: privilege (Nil-tenant SystemRole), target-user
// tenant, scope-vs-metadata consistency. Pins all three, fail-closed.

import (
	"context"
	"testing"

	pb "github.com/ggid/ggid/api/gen/policy/v1"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type r575RoleRepo struct {
	service.RoleRepo
	role *domain.Role
}

func (f *r575RoleRepo) GetByID(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*domain.Role, error) {
	return f.role, nil
}

type r575UserRoleRepo struct {
	service.UserRoleRepo
	assigns int
}

func (f *r575UserRoleRepo) Assign(_ context.Context, _ *domain.UserRole) error {
	f.assigns++
	return nil
}

type r575PolicyRepo struct {
	service.PolicyRepo
	userInTenant bool
}

func (f *r575PolicyRepo) PrincipalExistsInTenant(_ context.Context, _ uuid.UUID, _ domain.PrincipalType, _ uuid.UUID) (bool, error) {
	return f.userInTenant, nil
}

func new575GRPC(role *domain.Role, userInTenant bool) (*RoleHandler, *r575UserRoleRepo) {
	ur := &r575UserRoleRepo{}
	return NewRoleHandler(
		service.NewRoleService(&r575RoleRepo{role: role}, nil, ur),
		service.NewPolicyService(&r575PolicyRepo{userInTenant: userInTenant}),
		nil,
	), ur
}

func req575(roleID, userID, scopeID, grantedBy uuid.UUID) *pb.AssignRoleRequest {
	return &pb.AssignRoleRequest{
		UserId:    userID.String(),
		RoleId:    roleID.String(),
		ScopeId:   scopeID.String(),
		ScopeType: string(domain.ScopeOrganization),
		GrantedBy: grantedBy.String(),
	}
}

func grpcErr(t *testing.T, err error) codes.Code {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("not a grpc status error: %v", err)
	}
	return st.Code()
}

func TestGRPCAssignRole_F1_InstanceRoleDenied(t *testing.T) {
	roleID, userID, scope := uuid.New(), uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:wide", SystemRole: true} // Nil tenant
	h, ur := new575GRPC(role, true)

	_, err := h.AssignRole(context.Background(), req575(roleID, userID, scope, uuid.New()))
	if got := grpcErr(t, err); got != codes.PermissionDenied {
		t.Fatalf("Nil-tenant SystemRole via gRPC must be PermissionDenied, got %v", got)
	}
	if ur.assigns != 0 {
		t.Fatalf("no write expected, got %d", ur.assigns)
	}
}

func TestGRPCAssignRole_F2_TargetUserNotInTenant(t *testing.T) {
	scope := uuid.New()
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: scope}
	h, ur := new575GRPC(role, false)

	_, err := h.AssignRole(context.Background(), req575(roleID, userID, scope, uuid.New()))
	if got := grpcErr(t, err); got != codes.NotFound {
		t.Fatalf("cross-tenant target user must be NotFound, got %v", got)
	}
	if ur.assigns != 0 {
		t.Fatalf("no write expected, got %d", ur.assigns)
	}
}

func TestGRPCAssignRole_MetadataTenantMismatch(t *testing.T) {
	scope := uuid.New()
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: scope}
	h, _ := new575GRPC(role, true)

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-tenant-id", uuid.New().String())) // different tenant
	_, err := h.AssignRole(ctx, req575(roleID, userID, scope, uuid.New()))
	if got := grpcErr(t, err); got != codes.PermissionDenied {
		t.Fatalf("metadata/scope tenant mismatch must be PermissionDenied, got %v", got)
	}
}

func TestGRPCAssignRole_HappyPathStillAssigns(t *testing.T) {
	scope := uuid.New()
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: scope}
	h, ur := new575GRPC(role, true)

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-tenant-id", scope.String()))
	if _, err := h.AssignRole(ctx, req575(roleID, userID, scope, uuid.New())); err != nil {
		t.Fatalf("tenant-consistent assign must succeed, got %v", err)
	}
	if ur.assigns != 1 {
		t.Fatalf("expected exactly one assign, got %d", ur.assigns)
	}
}
