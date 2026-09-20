// Package repository provides data access for the Policy Engine.
package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)
import "github.com/ggid/ggid/pkg/errors"

// RoleRepository manages role persistence.
type RoleRepository struct {
	db *pgxpool.Pool
}

func NewRoleRepository(db *pgxpool.Pool) *RoleRepository {
	return &RoleRepository{db: db}
}

// Create inserts a new role.
func (r *RoleRepository) Create(ctx context.Context, role *domain.Role) error {
	query := `
		INSERT INTO roles (tenant_id, key, name, description, system_role, parent_role_id)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at, updated_at`
	err := r.db.QueryRow(ctx, query,
		role.TenantID, role.Key, role.Name, role.Description,
		role.SystemRole, role.ParentRoleID,
	).Scan(&role.ID, &role.CreatedAt, &role.UpdatedAt)
	if err != nil {
		if isDuplicateKey(err) {
			return errors.AlreadyExists("role", role.Key) // #357: was 500
		}
		return err
	}
	return nil
}

// GetByID retrieves a role by its ID and tenant.
func (r *RoleRepository) GetByID(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) (*domain.Role, error) {
	role := &domain.Role{}
	query := `
		SELECT id, tenant_id, key, name, description, system_role, parent_role_id, created_at, updated_at
		FROM roles WHERE id = $1 AND tenant_id = $2`
	err := r.db.QueryRow(ctx, query, id, tenantID).Scan(
		&role.ID, &role.TenantID, &role.Key, &role.Name, &role.Description,
		&role.SystemRole, &role.ParentRoleID, &role.CreatedAt, &role.UpdatedAt,
	)
	if err != nil {
		return nil, mapErr(err, "role", id.String())
	}
	return role, nil
}

// GetByIDs returns the set of role ids among ids that belong to tenantID
// in a single query (#540 B4 R313 - ListUserRoles N+1 fix).
func (r *RoleRepository) GetByIDs(ctx context.Context, ids []uuid.UUID, tenantID uuid.UUID) (map[uuid.UUID]bool, error) {
	if len(ids) == 0 {
		return map[uuid.UUID]bool{}, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT id FROM roles WHERE id = ANY($1) AND tenant_id = $2`, ids, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := make(map[uuid.UUID]bool, len(ids))
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		owned[id] = true
	}
	return owned, rows.Err()
}

// GetByKey retrieves a role by tenant + key.
func (r *RoleRepository) GetByKey(ctx context.Context, tenantID uuid.UUID, key string) (*domain.Role, error) {
	role := &domain.Role{}
	query := `
		SELECT id, tenant_id, key, name, description, system_role, parent_role_id, created_at, updated_at
		FROM roles WHERE tenant_id = $1 AND key = $2`
	err := r.db.QueryRow(ctx, query, tenantID, key).Scan(
		&role.ID, &role.TenantID, &role.Key, &role.Name, &role.Description,
		&role.SystemRole, &role.ParentRoleID, &role.CreatedAt, &role.UpdatedAt,
	)
	if err != nil {
		return nil, mapErr(err, "role", key)
	}
	return role, nil
}

// ListByTenant returns all roles for a tenant with pagination.
func (r *RoleRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Role, error) {
	query := `
		SELECT id, tenant_id, key, name, description, system_role, parent_role_id, created_at, updated_at
		FROM roles WHERE tenant_id = $1
		ORDER BY created_at DESC LIMIT $2 OFFSET $3`
	rows, err := r.db.Query(ctx, query, tenantID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	defer rows.Close()

	var roles []*domain.Role
	for rows.Next() {
		role := &domain.Role{}
		if err := rows.Scan(
			&role.ID, &role.TenantID, &role.Key, &role.Name, &role.Description,
			&role.SystemRole, &role.ParentRoleID, &role.CreatedAt, &role.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan role: %w", err)
		}
		roles = append(roles, role)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	return roles, nil
}

// CountChildren (#632 R45) COUNT pushdown for role child counts: the
// handler used to materialize up to 200 full roles (ListRoles pageSize
// cap) per role-detail request just to increment a counter - and miscount
// past the cap.
func (r *RoleRepository) CountChildren(ctx context.Context, parentID uuid.UUID, tenantID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM roles WHERE parent_role_id = $1 AND tenant_id = $2`,
		parentID, tenantID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count child roles: %w", err)
	}
	return n, nil
}

// Update modifies a role's mutable fields.
func (r *RoleRepository) Update(ctx context.Context, role *domain.Role, tenantID uuid.UUID) error {
	query := `
		UPDATE roles SET name = $2, description = $3, parent_role_id = $4, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $5 AND system_role = FALSE
		RETURNING updated_at`
	err := r.db.QueryRow(ctx, query, role.ID, role.Name, role.Description, role.ParentRoleID, tenantID).Scan(&role.UpdatedAt)
	if err != nil {
		return mapErr(err, "role", role.ID.String())
	}
	return nil
}

// Delete removes a non-system role.
func (r *RoleRepository) Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	cmd, err := r.db.Exec(ctx, `DELETE FROM roles WHERE id = $1 AND tenant_id = $2 AND system_role = FALSE`, id, tenantID)
	if err != nil {
		return fmt.Errorf("delete role: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return notFound("role", id.String())
	}
	return nil
}

// GetAncestorChain retrieves a role and all its ancestor roles (for inheritance resolution).
// Uses a recursive CTE to walk the parent_role_id chain.
// SECURITY (#571 F1 R326): the old seed compared tenant_id to a subquery on
// the SAME row (tautology) and the recursion step had no tenant filter, so a
// cross-tenant parent_role_id link walked into foreign tenants. The caller
// tenant is now a bound parameter on both steps.
// (#565 F7a R30) batch signature: the evaluator used to call this once per
// user role on every policy evaluation (N serial recursive CTEs); seeds are
// now ANY($1) - UNION dedupes shared ancestors across seeds.
func (r *RoleRepository) GetAncestorChain(ctx context.Context, roleIDs []uuid.UUID, tenantID uuid.UUID) ([]uuid.UUID, error) {
	query := `
		WITH RECURSIVE role_tree AS (
			SELECT id, parent_role_id FROM roles WHERE id = ANY($1) AND tenant_id = $2
			UNION
			SELECT r.id, r.parent_role_id FROM roles r
			JOIN role_tree rt ON r.id = rt.parent_role_id
			WHERE r.tenant_id = $2
		)
		SELECT id FROM role_tree`
	rows, err := r.db.Query(ctx, query, roleIDs, tenantID)
	if err != nil {
		return nil, fmt.Errorf("get role chain: %w", err)
	}
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("role ids: %w", err)
	}
	return ids, nil
}

// --- Role-Permission management ---

// GrantPermissions assigns permissions to a role.
// SECURITY: Only grants permissions that belong to the same tenant as the role
// or are system permissions. Prevents cross-tenant permission escalation.
func (r *RoleRepository) GrantPermissions(ctx context.Context, roleID uuid.UUID, permissionIDs []uuid.UUID, conditions map[string]any) (int, error) {
	if len(permissionIDs) == 0 {
		return 0, nil
	}
	condJSON, _ := json.Marshal(conditions)
	// Batch insert using UNNEST - single round-trip instead of N loops.
	// SECURITY: Subquery enforces tenant boundary (same-tenant or
	// system_perm). (#174 R69) instance-level system permissions
	// (tenants:create:all, system:impersonate:tenant, system:admin...)
	// are never grantable to a tenant role - only tenant-level system
	// permissions cross the boundary.
	tag, err := r.db.Exec(ctx, `
		INSERT INTO role_permissions (role_id, permission_id, conditions)
		SELECT $1, perm_id, $3
		FROM UNNEST($2::uuid[]) AS perm_id
		WHERE EXISTS (
			SELECT 1 FROM permissions p
			WHERE p.id = perm_id
			AND (p.tenant_id = (SELECT tenant_id FROM roles WHERE id = $1) OR (p.system_perm = true AND p.level = 'tenant'))
		)
		ON CONFLICT (role_id, permission_id) DO NOTHING
	`, roleID, permissionIDs, condJSON)
	if err != nil {
		return 0, fmt.Errorf("grant permission: %w", err)
	}
	// (#987 R68) the EXISTS filter drops permissions outside the tenant
	// boundary silently and ON CONFLICT skips duplicates; report the real
	// count so callers can distinguish "granted" from "granted nothing"
	// (the old contract answered 200 granted on a zero-row outcome).
	granted := int(tag.RowsAffected())
	if granted < len(permissionIDs) {
		slog.Warn("grant permissions: not all requested permissions were granted (tenant boundary or duplicates)",
			"role_id", roleID, "requested", len(permissionIDs), "granted", granted)
	}
	return granted, nil
}

// RevokePermissions removes permissions from a role.
func (r *RoleRepository) RevokePermissions(ctx context.Context, roleID uuid.UUID, permissionIDs []uuid.UUID) error {
	_, err := r.db.Exec(ctx,
		`DELETE FROM role_permissions WHERE role_id = $1 AND permission_id = ANY($2)`,
		roleID, permissionIDs)
	return err
}

// GetRolePermissionsByRole returns permissions bucketed per role ID in ONE
// query (#191 R75) - the batch3a/access-path handlers used to call
// GetRolePermissions per role (~1001 sequential roundtrips for 500 roles).
func (r *RoleRepository) GetRolePermissionsByRole(ctx context.Context, roleIDs []uuid.UUID, tenantID uuid.UUID) (map[uuid.UUID][]*domain.Permission, error) {
	query := `
		SELECT rp.role_id, p.id, p.tenant_id, p.key, p.name, p.resource_type, p.action, p.description, p.system_perm, p.level
		FROM permissions p
		JOIN role_permissions rp ON p.id = rp.permission_id
		WHERE rp.role_id = ANY($1) AND (p.tenant_id = $2 OR (p.system_perm = true AND p.level = 'tenant'))`
	rows, err := r.db.Query(ctx, query, roleIDs, tenantID)
	if err != nil {
		return nil, fmt.Errorf("get role permissions by role: %w", err)
	}
	defer rows.Close()

	result := make(map[uuid.UUID][]*domain.Permission, len(roleIDs))
	for rows.Next() {
		var roleID uuid.UUID
		p := &domain.Permission{}
		if err := rows.Scan(&roleID, &p.ID, &p.TenantID, &p.Key, &p.Name, &p.ResourceType, &p.Action, &p.Description, &p.SystemPerm, &p.Level); err != nil {
			return nil, err
		}
		result[roleID] = append(result[roleID], p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("role permissions map: %w", err)
	}
	return result, nil
}

// GetRolePermissions retrieves all permissions for a role (including inherited).
// roleIDs should include the role and all its ancestors.
func (r *RoleRepository) GetRolePermissions(ctx context.Context, roleIDs []uuid.UUID, tenantID uuid.UUID) ([]*domain.Permission, error) {
	query := `
		SELECT p.id, p.tenant_id, p.key, p.name, p.resource_type, p.action, p.description, p.system_perm, p.level
		FROM permissions p
		JOIN role_permissions rp ON p.id = rp.permission_id
		WHERE rp.role_id = ANY($1) AND (p.tenant_id = $2 OR (p.system_perm = true AND p.level = 'tenant'))` // (#174 R69) instance-level system perms never resolve into a tenant role's grants
	rows, err := r.db.Query(ctx, query, roleIDs, tenantID)
	if err != nil {
		return nil, fmt.Errorf("get role permissions: %w", err)
	}
	defer rows.Close()

	var perms []*domain.Permission
	for rows.Next() {
		p := &domain.Permission{}
		if err := rows.Scan(&p.ID, &p.TenantID, &p.Key, &p.Name, &p.ResourceType, &p.Action, &p.Description, &p.SystemPerm, &p.Level); err != nil {
			return nil, err
		}
		perms = append(perms, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("permissions: %w", err)
	}
	return perms, nil
}
