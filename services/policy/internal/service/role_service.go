package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

// tenantCtxKey is the context key for tenant isolation.
type tenantCtxKey struct{}

// TenantCtxKey is the exported version for use by HTTP handlers.
var TenantCtxKey = tenantCtxKey{}

type tenantCtx struct {
	tenantID uuid.UUID
}

// WithTenantContext returns a new context with the tenant ID embedded,
// so service methods can enforce tenant isolation.
func WithTenantContext(ctx context.Context, tenantID uuid.UUID) context.Context {
	return context.WithValue(ctx, TenantCtxKey, &tenantCtx{tenantID: tenantID})
}

// RoleRepo provides role persistence operations.
type RoleRepo interface {
	Create(ctx context.Context, role *domain.Role) error
	GetByID(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) (*domain.Role, error)
	// (#540 B4 R313) batched tenant-membership check: returns the set of
	// role ids among the given ids that belong to tenantID - replaces the
	// sequential GetByID loop in ListUserRoles (one round-trip, same
	// skip-not-error semantics).
	GetByIDs(ctx context.Context, ids []uuid.UUID, tenantID uuid.UUID) (map[uuid.UUID]bool, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Role, error)
	CountChildren(ctx context.Context, parentID uuid.UUID, tenantID uuid.UUID) (int, error) // (#632 R45)
	Update(ctx context.Context, role *domain.Role, tenantID uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
	GrantPermissions(ctx context.Context, roleID uuid.UUID, addIDs []uuid.UUID, conditions map[string]any) (int, error) // (#987 R68) returns rows actually granted (tenant-boundary filter can drop some or all)
	RevokePermissions(ctx context.Context, roleID uuid.UUID, permIDs []uuid.UUID) error
	GetRolePermissions(ctx context.Context, roleIDs []uuid.UUID, tenantID uuid.UUID) ([]*domain.Permission, error)
	// (#191 R75) per-role bucketed batch - one roundtrip per tenant instead
	// of two per role.
	GetRolePermissionsByRole(ctx context.Context, roleIDs []uuid.UUID, tenantID uuid.UUID) (map[uuid.UUID][]*domain.Permission, error)
}

// PermRepo provides permission persistence operations.
type PermRepo interface {
	Create(ctx context.Context, perm *domain.Permission) error
	ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Permission, error)
}

// UserRoleRepo provides user-role assignment operations.
type UserRoleRepo interface {
	Assign(ctx context.Context, ur *domain.UserRole) error
	Revoke(ctx context.Context, userID, roleID uuid.UUID, scopeType domain.ScopeType, scopeID uuid.UUID) error
	RevokeTemporaryOnly(ctx context.Context, userID, roleID uuid.UUID, scopeType domain.ScopeType, scopeID uuid.UUID) error
	ListByUser(ctx context.Context, userID uuid.UUID) ([]*domain.UserRole, error)
}

// RoleService handles role CRUD and user-role assignment operations.
type RoleService struct {
	roleRepo     RoleRepo
	permRepo     PermRepo
	userRoleRepo UserRoleRepo
}

// NewRoleService creates a new RoleService.
func NewRoleService(
	roleRepo RoleRepo,
	permRepo PermRepo,
	userRoleRepo UserRoleRepo,
) *RoleService {
	return &RoleService{roleRepo: roleRepo, permRepo: permRepo, userRoleRepo: userRoleRepo}
}

// CreateRole creates a new role in a tenant.
// validateReservedKey reports whether key collides with a system-reserved
// role key. Canonical for BOTH the REST and gRPC create paths (#441 R230).
func (s *RoleService) validateReservedKey(key string) error {
	// Prevent tenant admins from creating roles with reserved system role keys.
	// A tenant admin could otherwise create a role named "platform:admin",
	// assign it to themselves, and the gateway's cross-tenant check trusts
	// the roles claim — resulting in privilege escalation.
	reservedSystemRoles := map[string]bool{
		"platform:admin": true,
		"tenant:admin":   true,
		"tenant:auditor": true,
		"user:self":      true,
		// (#78 R36) key "admin" is in 042 admin_rows' key IN set — a
		// custom role with this key would match dynamic RBAC rows.
		"admin": true,
		// (#441 R230) the underscore variants previously lived ONLY in the
		// http layer's reserved list, so the gRPC CreateRole path (which
		// skips the http checks) could mint them. Canonical set lives here;
		// the http copy is redundant defense.
		"platform_admin": true,
		"tenant_admin":   true,
		"superadmin":     true,
		"super_admin":    true,
	}
	if reservedSystemRoles[strings.ToLower(strings.TrimSpace(key))] {
		return errors.New(errors.ErrInvalidArgument, "role key is reserved for system roles")
	}
	return nil
}

// validateCommaFree rejects comma-bearing keys/names (#441 sa-83): the
// mint-side whitelist (#440) would silently drop such scopes otherwise, so
// every creation path (REST AND gRPC) rejects them here with feedback.
func (s *RoleService) validateCommaFree(key, name string) error {
	if strings.Contains(key, ",") || strings.Contains(name, ",") {
		return errors.New(errors.ErrInvalidArgument, "role key/name must not contain commas")
	}
	return nil
}

// IsValidRoleKeyToken reports whether a role key fits the scope-token
// charset [A-Za-z0-9_:.\-]+ (no whitespace, no commas, no controls). It
// mirrors the oauth mint-side isValidScopeToken charset (R491 #744 family)
// and is exported so the REST createRole handler applies the same gate as
// the service layer.
func IsValidRoleKeyToken(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == ':' || r == '.' || r == '-':
		default:
			return false
		}
	}
	return true
}

// validateKeyTokenCharset (#994 R71) rejects role keys containing characters
// outside the scope-token charset. Role keys are joined into the
// whitespace-separated JWT scope claim at mint time
// (grant_password/grant_refresh/grant_authorization_code), and the gateway
// splits that claim on arbitrary whitespace (strings.Fields) - so a key like
// "editor platform:admin" passes the exact-match reserved-word gate above
// (TrimSpace + whole-string compare, "editor platform:admin" !=
// "platform:admin") AND the comma gate, yet still mints a discrete
// "platform:admin" scope = tenant admin -> platform admin escalation.
// Whitespace in a key is protocol-level injection: space IS the scope
// delimiter.
func (s *RoleService) validateKeyTokenCharset(key string) error {
	if !IsValidRoleKeyToken(key) {
		return errors.New(errors.ErrInvalidArgument,
			"role key must contain only letters, digits, '_', ':', '.', '-' (no spaces)")
	}
	return nil
}

func (s *RoleService) CreateRole(ctx context.Context, tenantID uuid.UUID, key, name, description string, parentRoleID *uuid.UUID) (*domain.Role, error) {
	if err := s.validateReservedKey(key); err != nil {
		return nil, err
	}
	if err := s.validateCommaFree(key, name); err != nil {
		return nil, err
	}
	// (#994 R71) canonical for BOTH REST and gRPC: a whitespace-bearing key
	// injects discrete scope tokens at mint time (see validateKeyTokenCharset).
	if err := s.validateKeyTokenCharset(key); err != nil {
		return nil, err
	}

	// Also block role NAMES that impersonate system roles (P1-10).
	// Prevents privilege escalation where a custom role named "platform:admin"
	// gets into the JWT roles claim and the static RBAC fallback trusts it.
	// (#78 R36) MUST stay in sync with the names/keys that confer admin_rows
	// in deploy/migrations/042_dynamic_rbac_seeds.sql — the gateway matches
	// the JWT roles claim on name OR key and a dynamic allow short-circuits
	// the static admin-scope gate, so any admin-conferring name not listed
	// here is a laundering vector (e.g. "Tenant Administrator" with a
	// harmless key granted full admin CRUD on 11 prefixes with zero scopes).
	reservedSystemNames := map[string]bool{
		"platform:admin":         true,
		"tenant:admin":           true,
		"tenant:auditor":         true,
		"administrator":          true,
		"platform admin":         true,
		"super admin":            true,
		"system admin":           true,
		"tenant administrator":   true, // 042 admin_rows name
		"platform administrator": true, // 042 admin_rows name
	}
	normalizedName := strings.ToLower(strings.TrimSpace(name))
	if reservedSystemNames[normalizedName] {
		return nil, errors.New(errors.ErrInvalidArgument, "role name is reserved for system roles")
	}

	// (R155, sa-7/9) The create path previously passed parent_role_id
	// through unvalidated, bypassing the same-tenant enforcement that
	// UpdateRole gets via SetParent - a cross-tenant/platform parent could
	// be injected at creation, and the recursive ancestor CTE (whose
	// recursive arm has no tenant filter) would then feed foreign role IDs
	// into ABAC policy matching. Enforce the same tenant check here.
	if parentRoleID != nil {
		parent, err := s.roleRepo.GetByID(ctx, *parentRoleID, tenantID)
		if err != nil {
			return nil, errors.Wrap(errors.ErrNotFound, "parent role not found", err)
		}
		if parent.TenantID != tenantID {
			return nil, errors.New(errors.ErrPermissionDenied, "parent role must belong to the same tenant")
		}
	}
	role := &domain.Role{
		TenantID:     tenantID,
		Key:          key,
		Name:         name,
		Description:  description,
		ParentRoleID: parentRoleID,
	}
	if err := s.roleRepo.Create(ctx, role); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create role", err)
	}
	return role, nil
}

// GetRole retrieves a role by ID.
// SECURITY: validates role belongs to the caller's tenant.
func (s *RoleService) GetRole(ctx context.Context, id uuid.UUID) (*domain.Role, error) {
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	return role, nil
}

// ListRoles lists roles for a tenant with pagination.
func (s *RoleService) ListRoles(ctx context.Context, tenantID uuid.UUID, page, pageSize int) ([]*domain.Role, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.roleRepo.ListByTenant(ctx, tenantID, pageSize, offset)
}

// CountChildRoles (#632 R45) COUNT pushdown - one indexed round-trip
// instead of materializing the tenant's roles per role-detail request.
func (s *RoleService) CountChildRoles(ctx context.Context, parentID, tenantID uuid.UUID) (int, error) {
	return s.roleRepo.CountChildren(ctx, parentID, tenantID)
}

// UpdateRole updates a role's name, description, or parent.
// SECURITY: validates role belongs to the caller's tenant.
func (s *RoleService) UpdateRole(ctx context.Context, id uuid.UUID, name, description *string, parentRoleID *uuid.UUID) (*domain.Role, error) {
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	if name != nil {
		// SECURITY (P1-10): block renaming to system role names — prevents
		// privilege escalation via JWT roles claim (same check as CreateRole).
		// (#78 R36) same 042-synced list as CreateRole.
		reservedSystemNames := map[string]bool{
			"platform:admin":         true,
			"tenant:admin":           true,
			"tenant:auditor":         true,
			"administrator":          true,
			"platform admin":         true,
			"super admin":            true,
			"system admin":           true,
			"tenant administrator":   true, // 042 admin_rows name
			"platform administrator": true, // 042 admin_rows name
		}
		normalizedName := strings.ToLower(strings.TrimSpace(*name))
		if reservedSystemNames[normalizedName] {
			return nil, errors.New(errors.ErrInvalidArgument, "role name is reserved for system roles")
		}
		role.Name = *name
	}
	if description != nil {
		role.Description = *description
	}
	if parentRoleID != nil {
		if *parentRoleID == uuid.Nil {
			// Clear parent — make root role. No cycle check needed.
			role.ParentRoleID = nil
		} else {
			// SECURITY: delegate to SetParent for cycle detection.
			updated, err := s.SetParent(ctx, id, *parentRoleID)
			if err != nil {
				return nil, err
			}
			return updated, nil
		}
	}
	if err := s.roleRepo.Update(ctx, role, tenantID); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "update role", err)
	}
	return role, nil
}

// SetParent sets the parent role and validates that no cycle is created.
// A role cannot be its own parent (directly or transitively).
func (s *RoleService) SetParent(ctx context.Context, roleID, parentID uuid.UUID) (*domain.Role, error) {
	if roleID == parentID {
		return nil, errors.New(errors.ErrInvalidArgument, "a role cannot be its own parent")
	}

	tenantID := tenantIDFromHTTPRequest(ctx)

	// Walk up the parent chain from parentID to detect cycles.
	visited := map[uuid.UUID]bool{roleID: true}
	current := parentID
	const maxDepth = 100
	for i := 0; i < maxDepth; i++ {
		if visited[current] {
			return nil, errors.New(errors.ErrFailedPrecondition, "cycle detected in role hierarchy")
		}
		visited[current] = true
		p, err := s.roleRepo.GetByID(ctx, current, tenantID)
		if err != nil {
			return nil, errors.Wrap(errors.ErrNotFound, "parent role not found", err)
		}
		if p.ParentRoleID == nil {
			break // reached root
		}
		current = *p.ParentRoleID
	}

	// SECURITY: If we exhausted maxDepth iterations without reaching root,
	// the parent chain is too deep to verify — reject to prevent undetected cycles.
	lastRole, err := s.roleRepo.GetByID(ctx, current, tenantID)
	if err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "verify parent chain depth", err)
	}
	if lastRole.ParentRoleID != nil {
		return nil, errors.New(errors.ErrInvalidArgument, "parent chain exceeds max depth, cycle cannot be verified")
	}

	role, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return nil, err
	}

	// SECURITY: Parent role must belong to the same tenant as the child role.
	parent, err := s.roleRepo.GetByID(ctx, parentID, tenantID)
	if err != nil {
		return nil, errors.Wrap(errors.ErrNotFound, "parent role not found", err)
	}
	if parent.TenantID != role.TenantID {
		return nil, errors.New(errors.ErrPermissionDenied, "parent role must belong to the same tenant")
	}

	role.ParentRoleID = &parentID
	if err := s.roleRepo.Update(ctx, role, tenantID); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "update role parent", err)
	}
	return role, nil
}

// DeleteRole deletes a non-system role.
func (s *RoleService) DeleteRole(ctx context.Context, id uuid.UUID) error {
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, id, tenantID)
	if err != nil {
		return err
	}
	if role.SystemRole {
		return errors.New(errors.ErrFailedPrecondition, "cannot delete system role")
	}
	return s.roleRepo.Delete(ctx, id, tenantID)
}

// validateRoleTenant ensures the role belongs to the caller's tenant.
// This prevents cross-tenant BOLA via UUID enumeration.
func validateRoleTenant(ctx context.Context, role *domain.Role) error {
	// System roles (tenant_id = uuid.Nil) are shared across tenants — allow access.
	if role.TenantID == uuid.Nil || role.SystemRole {
		return nil
	}
	// SECURITY: Fail-closed — require tenant context to match.
	// Check service-level context first, then fall back to pkg/tenant context.
	if tc, ok := ctx.Value(tenantCtxKey{}).(*tenantCtx); ok && tc != nil && tc.tenantID != uuid.Nil {
		if role.TenantID != tc.tenantID {
			return errors.New(errors.ErrNotFound, "role not found")
		}
		return nil
	}
	// Fall back to pkg/tenant context (set by ggidtenant.WithContext).
	if ptc, err := ggidtenant.FromContext(ctx); err == nil && ptc != nil && ptc.TenantID != uuid.Nil {
		if role.TenantID != ptc.TenantID {
			return errors.New(errors.ErrNotFound, "role not found")
		}
		return nil
	}
	if tenantID := tenantIDFromHTTPRequest(ctx); tenantID != uuid.Nil {
		if role.TenantID != tenantID {
			return errors.New(errors.ErrNotFound, "role not found")
		}
		return nil
	}
	// No tenant context at all — deny.
	return errors.New(errors.ErrPermissionDenied, "tenant context required")
}

// tenantIDFromHTTPRequest extracts tenantID from the request context.
// (#173 R69) The original reader used this package's private TenantCtxKey,
// which NO production code ever writes (the one writer lives in the
// handler package with a DIFFERENT Go key type; handlers actually inject
// ggidtenant.WithContext at http.go:258/:689). The resolver now reads the
// LIVE ggidtenant context first; the old key is kept as a fallback for
// any test that writes it directly.
func tenantIDFromHTTPRequest(ctx context.Context) uuid.UUID {
	if ptc, err := ggidtenant.FromContext(ctx); err == nil && ptc != nil && ptc.TenantID != uuid.Nil {
		return ptc.TenantID
	}
	if tc, ok := ctx.Value(TenantCtxKey).(*tenantCtx); ok && tc != nil {
		return tc.tenantID
	}
	return uuid.Nil
}

// AssignRole assigns a role to a user within a specific scope.
// SECURITY: Prevents self-assignment and cross-tenant role assignment.
func (s *RoleService) AssignRole(ctx context.Context, userID, roleID uuid.UUID, scopeType domain.ScopeType, scopeID, grantedBy uuid.UUID, expiresAt *time.Time) error {
	// (#961 R60) the DB column is a PG ENUM - anything outside its
	// vocabulary is a 22P01 500, not a server fault. Fail as a client
	// error at the edge.
	if !scopeType.Valid() {
		return errors.New(errors.ErrInvalidArgument, fmt.Sprintf("invalid scope_type %q (allowed: global, organization, department, team, resource)", scopeType))
	}
	// SECURITY FIX: Prevent self-assignment to avoid privilege escalation
	if userID == grantedBy {
		return errors.New(errors.ErrPermissionDenied, "cannot assign roles to yourself")
	}

	// Verify role exists AND belongs to the same tenant as the scope.
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return err
	}
	// SECURITY: If scopeID is a real tenant ID, the role must belong to that tenant.
	if scopeID != uuid.Nil && role.TenantID != uuid.Nil && role.TenantID != scopeID {
		return errors.New(errors.ErrPermissionDenied, "role does not belong to the target tenant")
	}
	ur := &domain.UserRole{
		UserID:    userID,
		RoleID:    roleID,
		ScopeType: scopeType,
		ScopeID:   scopeID,
		GrantedBy: grantedBy,
		ExpiresAt: expiresAt,
	}
	return s.userRoleRepo.Assign(ctx, ur)
}

// RevokeRole removes a role assignment from a user.
// SECURITY (R27 P1): validate role ownership before revoke — prevents
// cross-tenant role revocation by guessing UUIDs.
func (s *RoleService) RevokeRole(ctx context.Context, userID, roleID uuid.UUID, scopeType domain.ScopeType, scopeID uuid.UUID) error {
	// (#961 R60) same ENUM vocabulary guard as AssignRole (the revoke
	// predicates bind the same column).
	if !scopeType.Valid() {
		return errors.New(errors.ErrInvalidArgument, fmt.Sprintf("invalid scope_type %q (allowed: global, organization, department, team, resource)", scopeType))
	}
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return err
	}
	if scopeID != uuid.Nil && role.TenantID != uuid.Nil && role.TenantID != scopeID {
		return errors.New(errors.ErrPermissionDenied, "role does not belong to the target tenant")
	}
	return s.userRoleRepo.Revoke(ctx, userID, roleID, scopeType, scopeID)
}

// RevokeRoleTemporaryOnly removes only temporary (JIT-sourced) role assignments,
// preserving standing roles. Used by JIT revoke paths.
func (s *RoleService) RevokeRoleTemporaryOnly(ctx context.Context, userID, roleID uuid.UUID, scopeType domain.ScopeType, scopeID uuid.UUID) error {
	return s.userRoleRepo.RevokeTemporaryOnly(ctx, userID, roleID, scopeType, scopeID)
}

// ListUserRoles returns all roles assigned to a user.
// SECURITY (R27 P1): tenant-scoped — only return roles belonging to the
// caller's tenant. Prevents cross-tenant role enumeration.
func (s *RoleService) ListUserRoles(ctx context.Context, userID uuid.UUID) ([]*domain.UserRole, error) {
	allRoles, err := s.userRoleRepo.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	tenantID := tenantIDFromHTTPRequest(ctx)
	if tenantID == uuid.Nil {
		return allRoles, nil // internal/admin callers without tenant context
	}
	// (#540 B4 R313) the loop below issued one GetByID per user role (N+1,
	// live via gRPC ListUserRoles role_handler.go:184); a single batched
	// membership query serves. Skip-not-error semantics preserved: roles
	// outside the tenant are silently filtered, exactly as before.
	roleIDs := make([]uuid.UUID, 0, len(allRoles))
	for _, ur := range allRoles {
		roleIDs = append(roleIDs, ur.RoleID)
	}
	owned, err := s.roleRepo.GetByIDs(ctx, roleIDs, tenantID)
	if err != nil {
		return nil, err
	}
	filtered := make([]*domain.UserRole, 0, len(allRoles))
	for _, ur := range allRoles {
		if owned[ur.RoleID] {
			filtered = append(filtered, ur)
		}
	}
	return filtered, nil
}

// --- Permission management ---

// reservedPermissionKeys are keys that must never be user-created because
// they trigger universal bypass in rbac.HasPermission.
var reservedPermissionKeys = map[string]bool{
	"admin": true, "system:admin": true, "superadmin": true,
	"platform:admin": true, // HasPermission bypass key (R247)
}

// CreatePermission creates a new permission.
func (s *RoleService) CreatePermission(ctx context.Context, perm *domain.Permission) (*domain.Permission, error) {
	// SECURITY: Prevent creation of reserved permission keys that trigger admin bypass.
	if reservedPermissionKeys[perm.Key] {
		return nil, errors.New(errors.ErrInvalidArgument, "permission key '"+perm.Key+"' is reserved")
	}
	if err := s.permRepo.Create(ctx, perm); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create permission", err)
	}
	return perm, nil
}

// ListPermissions lists permissions for a tenant.
func (s *RoleService) ListPermissions(ctx context.Context, tenantID uuid.UUID, page, pageSize int) ([]*domain.Permission, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.permRepo.ListByTenant(ctx, tenantID, pageSize, offset)
}

// GrantPermissionsToRole assigns permissions to a role. (#987 R68) It
// returns the number of permissions actually granted: the repo's
// tenant-boundary filter can drop some or all requested IDs, which used to
// surface as a bare 200 "granted" with zero rows landed.
func (s *RoleService) GrantPermissionsToRole(ctx context.Context, roleID uuid.UUID, permissionIDs []uuid.UUID) (int, error) {
	// SECURITY: Validate the role belongs to the caller's tenant before modifying.
	tenantID := tenantIDFromHTTPRequest(ctx)
	// (#891 R30) a missing tenant context must fail closed: it used to
	// degrade to uuid.Nil, which is exactly the tenant_id of PLATFORM
	// roles - the fallback uniquely unlocked the most sensitive role set
	// (LevelInstance permissions via the repo's tenant-derived subquery).
	if tenantID == uuid.Nil {
		return 0, errors.New(errors.ErrPermissionDenied, "tenant context required")
	}
	_, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return 0, errors.Wrap(errors.ErrNotFound, "role not found", err)
	}
	return s.roleRepo.GrantPermissions(ctx, roleID, permissionIDs, nil)
}

// RevokePermissionsFromRole removes permissions from a role.
func (s *RoleService) RevokePermissionsFromRole(ctx context.Context, roleID uuid.UUID, permissionIDs []uuid.UUID) error {
	// SECURITY: Validate the role belongs to the caller's tenant before modifying.
	tenantID := tenantIDFromHTTPRequest(ctx)
	// (#891 R30) same fail-closed gate as GrantPermissionsToRole.
	if tenantID == uuid.Nil {
		return errors.New(errors.ErrPermissionDenied, "tenant context required")
	}
	_, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return errors.Wrap(errors.ErrNotFound, "role not found", err)
	}
	return s.roleRepo.RevokePermissions(ctx, roleID, permissionIDs)
}

// GetRolePermissions returns all permissions assigned to a role.
func (s *RoleService) GetRolePermissions(ctx context.Context, roleID uuid.UUID) ([]*domain.Permission, error) {
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return nil, err
	}
	return s.roleRepo.GetRolePermissions(ctx, []uuid.UUID{roleID}, role.TenantID)
}

// GetPermissionsForRoles (#191 R75) returns permissions bucketed per role
// in O(#tenants) roundtrips instead of 2-per-role - the aggregation handlers
// (recommendations / risk summary / role mining / hierarchy / access-path)
// used to issue ~1001 sequential queries for a 500-role tenant sweep.
func (s *RoleService) GetPermissionsForRoles(ctx context.Context, roles []*domain.Role) (map[uuid.UUID][]*domain.Permission, error) {
	result := make(map[uuid.UUID][]*domain.Permission, len(roles))
	if len(roles) == 0 {
		return result, nil
	}
	// Group role IDs by their owning tenant (roles come from ListRoles, which
	// may span tenants when called with uuid.Nil).
	byTenant := map[uuid.UUID][]uuid.UUID{}
	for _, role := range roles {
		byTenant[role.TenantID] = append(byTenant[role.TenantID], role.ID)
	}
	for tenantID, ids := range byTenant {
		bucketed, err := s.roleRepo.GetRolePermissionsByRole(ctx, ids, tenantID)
		if err != nil {
			return nil, err
		}
		for rid, perms := range bucketed {
			result[rid] = perms
		}
	}
	return result, nil
}

// GetEffectivePermissions returns all permissions that a role effectively has,
// including permissions inherited from all ancestor (parent) roles.
// This matches the Evaluator's inheritance model: a child role inherits all
// permissions of its ancestors (GetAncestorChain).
func (s *RoleService) GetEffectivePermissions(ctx context.Context, roleID uuid.UUID) ([]*domain.Permission, error) {
	// Get the target role to find its tenant.
	tenantID := tenantIDFromHTTPRequest(ctx)
	role, err := s.roleRepo.GetByID(ctx, roleID, tenantID)
	if err != nil {
		return nil, err
	}

	// Get all roles in the tenant to build the hierarchy map.
	allRoles, err := s.roleRepo.ListByTenant(ctx, role.TenantID, 500, 0)
	if err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "list roles for hierarchy", err)
	}

	// Build child → parent map for upward traversal.
	roleMap := map[uuid.UUID]*domain.Role{}
	for _, r := range allRoles {
		roleMap[r.ID] = r
	}

	// Walk UP from target role through parent chain (matches Evaluator behavior).
	visited := map[uuid.UUID]bool{}
	var allRoleIDs []uuid.UUID
	current := roleID
	for current != uuid.Nil && !visited[current] {
		visited[current] = true
		allRoleIDs = append(allRoleIDs, current)
		r, ok := roleMap[current]
		if !ok || r.ParentRoleID == nil {
			break
		}
		current = *r.ParentRoleID
	}

	if len(allRoleIDs) == 0 {
		return []*domain.Permission{}, nil
	}

	return s.roleRepo.GetRolePermissions(ctx, allRoleIDs, role.TenantID)
}
