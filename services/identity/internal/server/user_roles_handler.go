package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// UserRoleAssignment represents a role assigned to a user.
type UserRoleAssignment struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	RoleID     string    `json:"role_id"`
	RoleName   string    `json:"role_name"`
	AssignedAt time.Time `json:"assigned_at"`
	AssignedBy string    `json:"assigned_by"`
}

// GET /api/v1/users/{id}/roles — list roles for a user (from DB)
// POST /api/v1/users/{id}/roles — assign a role to a user (writes to DB)
// DELETE /api/v1/users/{id}/roles/{roleId} — revoke a role (deletes from DB)
func (h *HTTPHandler) handleUserRoles(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	parts := splitUserPath(r.URL.Path)
	// (#79 R36) nil-safe: tests and degraded startup construct handlers
	// without a service; the branches below already handle pool == nil.
	var pool *pgxpool.Pool
	if h.svc != nil {
		pool = h.svc.Pool()
	}

	// SECURITY: extract caller's tenant from JWT-verified context only.
	// Never fall back to forgeable X-Tenant-ID header.
	callerTenantID := ""
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil && tc.TenantID != uuid.Nil {
		callerTenantID = tc.TenantID.String()
	}
	// SECURITY: fail-closed — require tenant context to prevent cross-tenant data leakage.
	if callerTenantID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant context required"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		if pool == nil {
			writeJSON(w, http.StatusOK, map[string]any{"roles": []UserRoleAssignment{}})
			return
		}
		// SECURITY: filter by caller's tenant to prevent cross-tenant role access.
		// (#79 R36) The fail-closed tenant check above guarantees
		// callerTenantID != "" - the former else-branch (re-deriving the
		// same value from the same context) was unreachable dead code.
		rows, err := pool.Query(ctx, `
			SELECT ur.user_id::text, ur.role_id::text, COALESCE(r.name, r.key, ur.role_id::text), ur.created_at, COALESCE(ur.granted_by::text, '')
			FROM user_roles ur
			LEFT JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = $1 AND r.tenant_id = $2
			ORDER BY ur.created_at DESC
			LIMIT 200
		`, userID, callerTenantID)
		if err != nil {
			// (#593 R31) a DB outage must NOT read as "zero role
			// assignments" for authorization-relevant data - match the
			// rows.Err() 500 contract below instead of a fabricated 200.
			writeJSONError(w, http.StatusInternalServerError, "failed to list user roles")
			return
		}
		defer rows.Close()

		roles := []UserRoleAssignment{}
		for rows.Next() {
			var a UserRoleAssignment
			if err := rows.Scan(&a.UserID, &a.RoleID, &a.RoleName, &a.AssignedAt, &a.AssignedBy); err != nil {
				continue
			}
			a.ID = a.UserID + "/" + a.RoleID
			roles = append(roles, a)
		}
		if err := rows.Err(); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list user roles") // (#172 R69)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"roles": roles})

	case http.MethodPost:
		var req struct {
			RoleID   string `json:"role_id"`
			RoleName string `json:"role_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.RoleID == "" {
			writeJSONError(w, http.StatusBadRequest, "role_id is required")
			return
		}

		roleUUID, err := uuid.Parse(req.RoleID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid role_id: must be a valid UUID")
			return
		}

		// Get authenticated user ID from gateway header.
		// (#79 R36) Fail closed: the deployed path is safe because the gateway
		// director rewrites X-User-ID from the JWT (router.go), but identity
		// performs no JWT verification of its own - a missing/unparseable actor
		// previously degraded silently to uuid.Nil, voiding both the
		// self-assignment guard and the audit trail on any non-gateway path.
		// Validated before the pool check so the input contract is enforced
		// even when the database is unavailable.
		grantedByStr := r.Header.Get("X-User-ID")
		grantedBy, err := uuid.Parse(grantedByStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "authenticated caller (X-User-ID) required")
			return
		}

		// (#418 R216) admin gate on grant (delegation_handler.go in-file
		// precedent): the gateway AdminOnlyPaths prefix covers routed
		// traffic, but the bare mux trusts X-Scopes on direct-to-identity
		// access (#410 family) - previously any same-tenant authenticated
		// caller could assign roles to others (privilege escalation at
		// next JWT mint; two non-admins could even swap admin via mutual
		// grants, since the self-assignment block only covers A==B).
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}

		// SECURITY: Prevent self-role-assignment - users cannot elevate their own privileges.
		if grantedBy == userID && userID != uuid.Nil {
			writeJSONError(w, http.StatusForbidden, "cannot assign roles to yourself")
			return
		}

		if pool == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "database not available")
			return
		}

		// Get role name and tenant from roles table if not provided
		roleTenant := uuid.Nil
		// SECURITY: verify the role belongs to the caller's tenant.
		if callerTenantID != "" {
			callerTID, _ := uuid.Parse(callerTenantID)
			_ = pool.QueryRow(ctx, `SELECT name, tenant_id FROM roles WHERE id = $1 AND tenant_id = $2`, roleUUID, callerTID).Scan(&req.RoleName, &roleTenant)
			if roleTenant == uuid.Nil {
				writeJSONError(w, http.StatusNotFound, "role not found in your tenant")
				return
			}
		} else {
			// SECURITY: No tenant context available — fail closed.
			writeJSONError(w, http.StatusForbidden, "tenant context required for role assignment")
			return
		}
		// backward compat: default tenant if still nil
		if roleTenant == uuid.Nil {
			roleTenant = defaultTenantID()
		}

		// SECURITY: Verify target user belongs to caller's tenant (BOLA protection).
		if callerTenantID != "" {
			callerTID, _ := uuid.Parse(callerTenantID)
			var userTenantCheck int
			err = pool.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 AND tenant_id = $2`, userID, callerTID).Scan(&userTenantCheck)
			if err != nil {
				writeJSONError(w, http.StatusNotFound, "user not found in your tenant")
				return
			}
		}

		assignment := UserRoleAssignment{
			UserID:     userID.String(),
			RoleID:     req.RoleID,
			RoleName:   req.RoleName,
			AssignedAt: time.Now(),
			AssignedBy: grantedByStr,
		}

		// Insert into user_roles table (ON CONFLICT DO NOTHING for idempotency)
		_, err = pool.Exec(ctx, `
			INSERT INTO user_roles (user_id, role_id, scope_type, scope_id, granted_by)
			VALUES ($1, $2, 'global', $3, $4)
			ON CONFLICT DO NOTHING
		`, userID, roleUUID, roleTenant, grantedBy)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to assign role")
			return
		}
		// (#79 R36) Privilege changes are the highest-sensitivity operations -
		// publish an audit event (best-effort, like every other handler here).
		callerTID, _ := uuid.Parse(callerTenantID)
		h.publishAuditEvent("role.grant", "success", "user_role", roleUUID, callerTID, grantedBy)
		// (#147 R59) the users:default list cache embeds per-user roles;
		// grant/revoke previously left it stale for up to 30s.
		globalTTLCache.Invalidate("users:default:")
		writeJSON(w, http.StatusCreated, assignment)

	case http.MethodDelete:
		if len(parts) < 6 {
			writeJSONError(w, http.StatusBadRequest, "role ID is required")
			return
		}
		roleID := parts[5]
		roleUUID, err := uuid.Parse(roleID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid role_id")
			return
		}

		// (#418 R216) admin gate on revoke - same bare-mux rationale as
		// the grant arm; previously any caller could strip roles from
		// another user (permission-stripping DoS).
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}

		if pool == nil {
			writeJSONError(w, http.StatusNotFound, "role assignment not found")
			return
		}

		// SECURITY: only delete roles within the caller's tenant.
		// (#79 R36) The fail-closed tenant check guarantees callerTenantID != "".
		// (#492 R281) parent-side check added: the grant arm (:164-172,
		// BOLA protection) verifies the USER belongs to the caller's
		// tenant; the delete arm checked only the role - a caller could
		// strip roles from a cross-tenant user_id (legacy/seed rows).
		var parentOK bool
		if perr := pool.QueryRow(ctx,
			`SELECT 1 FROM users WHERE id = $1 AND tenant_id = $2`,
			userID, callerTenantID).Scan(&parentOK); perr != nil || !parentOK {
			writeJSONError(w, http.StatusNotFound, "role assignment not found")
			return
		}
		cmd, err2 := pool.Exec(ctx, `
			DELETE FROM user_roles WHERE user_id = $1 AND role_id = $2
			AND role_id IN (SELECT id FROM roles WHERE tenant_id = $3)
		`, userID, roleUUID, callerTenantID)
		if err2 != nil || cmd.RowsAffected() == 0 {
			writeJSONError(w, http.StatusNotFound, "role assignment not found")
			return
		}
		// (#79 R36) Audit the revocation; actor from the gateway-verified header.
		revokedBy, err := uuid.Parse(r.Header.Get("X-User-ID"))
		if err != nil {
			revokedBy = uuid.Nil // revocation already committed; audit actor unknown
		}
		callerTID, _ := uuid.Parse(callerTenantID)
		h.publishAuditEvent("role.revoke", "success", "user_role", roleUUID, callerTID, revokedBy)
		globalTTLCache.Invalidate("users:default:")
		writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// splitUserPath splits a URL path into non-empty segments.
func splitUserPath(path string) []string {
	var parts []string
	cur := ""
	for _, c := range path {
		if c == '/' {
			if cur != "" {
				parts = append(parts, cur)
				cur = ""
			}
		} else {
			cur += string(c)
		}
	}
	if cur != "" {
		parts = append(parts, cur)
	}
	return parts
}
