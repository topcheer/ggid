package handler

import (
	"context"
	"strconv"
	"time"

	pb "github.com/ggid/ggid/api/gen/policy/v1"
	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// RoleHandler implements the RoleService gRPC interface.
type RoleHandler struct {
	pb.UnimplementedRoleServiceServer
	roleSvc   *service.RoleService
	policySvc *service.PolicyService
	auditor   *audit.Publisher
	// sodCheck (#588 R30) is the fail-closed SoD gate shared with the HTTP
	// assign path (wired in cmd/main over HTTPServer.CheckSODForAssignment);
	// nil skips (zero-value/test compatibility).
	sodCheck func(ctx context.Context, tenantID, userID uuid.UUID, newRoleKey string) (string, bool, error)
}

// SetSODCheck injects the fail-closed SoD gate (#588 R30); see RoleHandler.
func (h *RoleHandler) SetSODCheck(f func(ctx context.Context, tenantID, userID uuid.UUID, newRoleKey string) (string, bool, error)) {
	h.sodCheck = f
}

func NewRoleHandler(roleSvc *service.RoleService, policySvc *service.PolicyService, auditor *audit.Publisher, sodCheck func(ctx context.Context, tenantID, userID uuid.UUID, newRoleKey string) (string, bool, error)) *RoleHandler {
	return &RoleHandler{roleSvc: roleSvc, policySvc: policySvc, auditor: auditor, sodCheck: sodCheck}
}

func (h *RoleHandler) CreateRole(ctx context.Context, req *pb.CreateRoleRequest) (*pb.Role, error) {
	tenantID, err := uuid.Parse(req.GetTenantId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid tenant_id")
	}
	// SECURITY (R232): cross-check body tenant_id against gRPC metadata
	// (same pattern as ListRoles L68).
	if err := validateTenantFromMetadata(ctx, req.GetTenantId()); err != nil {
		return nil, err
	}
	var parentID *uuid.UUID
	if req.ParentRoleId != nil && *req.ParentRoleId != "" {
		pid, err := uuid.Parse(*req.ParentRoleId)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid parent_role_id")
		}
		parentID = &pid
	}
	role, err := h.roleSvc.CreateRole(ctx, tenantID, req.GetKey(), req.GetName(), req.GetDescription(), parentID)
	if err != nil {
		return nil, toGRPCError(err)
	}
	h.emitAudit("role.create", "success", tenantID, uuid.Nil, "roles", role.ID.String())
	return roleToProto(role), nil
}

func (h *RoleHandler) GetRole(ctx context.Context, req *pb.GetRoleRequest) (*pb.Role, error) {
	id, err := uuid.Parse(req.GetId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid id")
	}
	role, err := h.roleSvc.GetRole(ctx, id)
	if err != nil {
		return nil, toGRPCError(err)
	}
	// SECURITY (R232): GetRoleRequest has no tenant_id field — verify
	// the caller's metadata tenant matches the role's tenant (IDOR,
	// same pattern as audit GetEvent in f5aa68fbb).
	if err := validateTenantFromMetadata(ctx, role.TenantID.String()); err != nil {
		return nil, err
	}
	return roleToProto(role), nil
}

func (h *RoleHandler) ListRoles(ctx context.Context, req *pb.ListRolesRequest) (*pb.ListRolesResponse, error) {
	tenantID, err := uuid.Parse(req.GetTenantId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid tenant_id")
	}
	if err := validateTenantFromMetadata(ctx, req.GetTenantId()); err != nil {
		return nil, err
	}
	pageSize := int(req.GetPageSize())
	page := parsePageToken(req.GetPageToken())
	roles, err := h.roleSvc.ListRoles(ctx, tenantID, page, pageSize)
	if err != nil {
		return nil, toGRPCError(err)
	}
	pbRoles := make([]*pb.Role, len(roles))
	for i, r := range roles {
		pbRoles[i] = roleToProto(r)
	}
	resp := &pb.ListRolesResponse{Roles: pbRoles}
	if len(roles) == pageSize {
		resp.NextPageToken = strconv.Itoa(page + 1)
	}
	return resp, nil
}

func (h *RoleHandler) UpdateRole(ctx context.Context, req *pb.UpdateRoleRequest) (*pb.Role, error) {
	id, err := uuid.Parse(req.GetId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid id")
	}
	var parentID *uuid.UUID
	if req.ParentRoleId != nil && *req.ParentRoleId != "" {
		pid, err := uuid.Parse(*req.ParentRoleId)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid parent_role_id")
		}
		parentID = &pid
	}
	role, err := h.roleSvc.UpdateRole(ctx, id, req.Name, req.Description, parentID)
	if err != nil {
		return nil, toGRPCError(err)
	}
	return roleToProto(role), nil
}

func (h *RoleHandler) DeleteRole(ctx context.Context, req *pb.DeleteRoleRequest) (*pb.DeleteRoleResponse, error) {
	id, err := uuid.Parse(req.GetId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid id")
	}
	if err := h.roleSvc.DeleteRole(ctx, id); err != nil {
		return nil, toGRPCError(err)
	}
	return &pb.DeleteRoleResponse{}, nil
}

func (h *RoleHandler) AssignRole(ctx context.Context, req *pb.AssignRoleRequest) (*pb.AssignRoleResponse, error) {
	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user_id")
	}
	roleID, err := uuid.Parse(req.GetRoleId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid role_id")
	}
	scopeID, err := uuid.Parse(req.GetScopeId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid scope_id")
	}
	grantedBy, err := uuid.Parse(req.GetGrantedBy())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid granted_by")
	}
	// (#575 F1/F2 R28, sa-57 sibling-path gap) the HTTP single-assign path
	// gained a privilege gate + target-user tenant check; this registered
	// gRPC sibling had neither. Gates, fail-closed:
	// (F1) gRPC metadata carries no gateway-verified caller role, so
	//      instance-level (Nil-tenant SystemRole) assignment is rejected
	//      outright - platform assigns belong on the HTTP path.
	// (F2) the target user must exist in the target tenant scope.
	// (scope) metadata tenant (when present) must match the target scope.
	if err := validateTenantFromMetadata(ctx, scopeID.String()); err != nil {
		return nil, err
	}
	role, err := h.roleSvc.GetRole(ctx, roleID)
	if err != nil {
		return nil, status.Error(codes.NotFound, "role not found")
	}
	if role != nil && role.TenantID == uuid.Nil && role.SystemRole {
		return nil, status.Error(codes.PermissionDenied, "instance-level roles cannot be assigned via gRPC")
	}
	// (#588 R30) SoD gate mirroring the HTTP path's fail-closed posture:
	// violation -> PermissionDenied; lookup error -> Unavailable; the
	// assignment never proceeds when the check cannot run.
	if h.sodCheck != nil {
		reason, blocked, err := h.sodCheck(ctx, scopeID, userID, role.Key)
		if err != nil {
			return nil, status.Error(codes.Unavailable, "SoD check unavailable")
		}
		if blocked {
			return nil, status.Error(codes.PermissionDenied, "SoD violation: "+reason)
		}
	}
	if h.policySvc != nil {
		ok, err := h.policySvc.UserExistsInTenant(ctx, scopeID, userID)
		if err != nil {
			return nil, status.Error(codes.Internal, "user validation failed")
		}
		if !ok {
			return nil, status.Error(codes.NotFound, "user not found in caller tenant")
		}
	}
	var expiresAt *time.Time
	if req.GetExpiresAt() != nil {
		t := req.GetExpiresAt().AsTime()
		expiresAt = &t
	}
	// (#961 R60) reject scope_type values outside the DB ENUM vocabulary
	// as InvalidArgument instead of a 22P01-flavored Internal.
	if !domain.ScopeType(req.GetScopeType()).Valid() {
		return nil, status.Error(codes.InvalidArgument, "invalid scope_type (allowed: global, organization, department, team, resource)")
	}
	if err := h.roleSvc.AssignRole(ctx, userID, roleID, domain.ScopeType(req.GetScopeType()), scopeID, grantedBy, expiresAt); err != nil {
		return nil, toGRPCError(err)
	}
	h.emitAudit("role.assign", "success", tenantIDFromContext(ctx), grantedBy, "roles", roleID.String())
	return &pb.AssignRoleResponse{}, nil
}

func (h *RoleHandler) RevokeRole(ctx context.Context, req *pb.RevokeRoleRequest) (*pb.RevokeRoleResponse, error) {
	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user_id")
	}
	roleID, err := uuid.Parse(req.GetRoleId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid role_id")
	}
	scopeID, err := uuid.Parse(req.GetScopeId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid scope_id")
	}
	if err := h.roleSvc.RevokeRole(ctx, userID, roleID, domain.ScopeType(req.GetScopeType()), scopeID); err != nil {
		return nil, toGRPCError(err)
	}
	h.emitAudit("role.revoke", "success", tenantIDFromContext(ctx), uuid.Nil, "roles", roleID.String())
	return &pb.RevokeRoleResponse{}, nil
}

func (h *RoleHandler) ListUserRoles(ctx context.Context, req *pb.ListUserRolesRequest) (*pb.ListUserRolesResponse, error) {
	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user_id")
	}
	userRoles, err := h.roleSvc.ListUserRoles(ctx, userID)
	if err != nil {
		return nil, toGRPCError(err)
	}
	entries := make([]*pb.UserRoleEntry, len(userRoles))
	for i, ur := range userRoles {
		entries[i] = &pb.UserRoleEntry{
			RoleId:    ur.RoleID.String(),
			ScopeType: string(ur.ScopeType),
			ScopeId:   ur.ScopeID.String(),
		}
		if ur.ExpiresAt != nil {
			entries[i].ExpiresAt = timestamppb.New(*ur.ExpiresAt)
		}
	}
	return &pb.ListUserRolesResponse{Roles: entries}, nil
}

// --- Helpers ---

func roleToProto(r *domain.Role) *pb.Role {
	p := &pb.Role{
		Id:          r.ID.String(),
		TenantId:    r.TenantID.String(),
		Key:         r.Key,
		Name:        r.Name,
		Description: r.Description,
		SystemRole:  r.SystemRole,
	}
	if r.ParentRoleID != nil {
		s := r.ParentRoleID.String()
		p.ParentRoleId = &s
	}
	if !r.CreatedAt.IsZero() {
		p.CreatedAt = timestamppb.New(r.CreatedAt)
	}
	if !r.UpdatedAt.IsZero() {
		p.UpdatedAt = timestamppb.New(r.UpdatedAt)
	}
	return p
}

// parsePageToken parses a page token into a page number (1-based).
// Empty or invalid token returns page 1.
func parsePageToken(token string) int {
	if token == "" {
		return 1
	}
	page, err := strconv.Atoi(token)
	if err != nil || page < 1 {
		return 1
	}
	return page
}

// toGRPCError converts a GGIDError to a gRPC status error.
func toGRPCError(err error) error {
	if ge, ok := errors.AsGGIDError(err); ok {
		switch ge.Code {
		case errors.ErrNotFound:
			return status.Error(codes.NotFound, ge.Message)
		case errors.ErrAlreadyExists:
			return status.Error(codes.AlreadyExists, ge.Message)
		case errors.ErrInvalidArgument:
			return status.Error(codes.InvalidArgument, ge.Message)
		case errors.ErrPermissionDenied:
			return status.Error(codes.PermissionDenied, ge.Message)
		case errors.ErrFailedPrecondition:
			return status.Error(codes.FailedPrecondition, ge.Message)
		default:
			return status.Error(codes.Internal, ge.Message)
		}
	}
	return status.Error(codes.Internal, "internal error")
}

// emitAudit publishes an audit event if the publisher is configured.
// It's best-effort — failures are silently dropped.
func (h *RoleHandler) emitAudit(action, result string, tenantID, actorID uuid.UUID, resourceType, resourceID string) {
	if h.auditor == nil {
		return
	}
	h.auditor.PublishAsync(audit.Event{
		TenantID:     tenantID,
		ActorType:    "user",
		ActorID:      actorID,
		Action:       action,
		Result:       result,
		ResourceType: resourceType,
		ResourceID:   uuid.MustParse(resourceID),
	})
}

// tenantIDFromContext extracts the tenant ID from the request header or context.
// It checks the X-Tenant-ID header first, then falls back to uuid.Nil.
func tenantIDFromContext(ctx context.Context) uuid.UUID {
	// Check if the context has a tenant context attached
	if tc, ok := ctx.Value(tenantCtxKey{}).(*tenantCtx); ok && tc != nil {
		return tc.tenantID
	}
	return uuid.Nil
}

type tenantCtxKey struct{}

type tenantCtx struct {
	tenantID uuid.UUID
}

// WithTenantContext attaches a tenant ID to the context.
func WithTenantContext(ctx context.Context, tenantID uuid.UUID) context.Context {
	return context.WithValue(ctx, tenantCtxKey{}, &tenantCtx{tenantID: tenantID})
}
