package httpserver

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// handleRolesSubpath dispatches /api/v1/roles/{id} and /api/v1/roles/{id}/permissions
func (s *HTTPServer) handleRolesSubpath(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	// /api/v1/roles/{id}/permissions
	if strings.HasSuffix(path, "/permissions") {
		// PUT → route-based RBAC (console navigation permissions)
		if r.Method == http.MethodPut {
			s.handleRoleRoutePermissions(w, r)
			return
		}
		// GET → route-based RBAC only if explicitly requested via ?type=route
		// Otherwise use legacy handler (role_permissions table) for consistency with POST/DELETE
		if r.Method == http.MethodGet && s.pool != nil && r.URL.Query().Get("type") == "route" {
			s.handleRoleRoutePermissions(w, r)
			return
		}
		// Extract role ID from path for legacy handler
		parts := strings.Split(strings.TrimSuffix(path, "/permissions"), "/")
		roleIDStr := parts[len(parts)-1]
		roleID, err := uuid.Parse(roleIDStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid role ID")
			return
		}
		s.handleRolePermissions(w, r, roleID)
		return
	}
	// /api/v1/roles/{id}
	s.handleRoleByID(w, r)
}

// RoleRoutePermission represents a single route permission for a role.
type RoleRoutePermission struct {
	RoleID          string `json:"role_id"`
	RoutePrefix     string `json:"route_prefix"`
	PermissionLevel string `json:"permission_level"` // read/write/admin
}

// System roles whose permissions cannot be modified.
var systemRoles = map[string]bool{
	"platform:admin": true,
	"tenant:admin":   true,
	"tenant:auditor": true,
	"user:self":      true,
}

// GET /api/v1/roles/{id}/permissions — list route permissions for a role
// PUT /api/v1/roles/{id}/permissions — replace all route permissions (overwrite)
func (s *HTTPServer) handleRoleRoutePermissions(w http.ResponseWriter, r *http.Request) {
	roleID := strings.TrimPrefix(r.URL.Path, "/api/v1/roles/")
	roleID = strings.TrimSuffix(roleID, "/permissions")
	roleID = strings.TrimSpace(roleID)
	if roleID == "" || roleID == "/permissions" {
		writeJSONError(w, http.StatusBadRequest, "role ID is required")
		return
	}
	// SECURITY (R22 P1): Verify role belongs to caller's tenant.
	tid := callerTenant(r)
	if s.pool != nil {
		var roleTenantID string
		if err := s.pool.QueryRow(r.Context(), `SELECT tenant_id FROM roles WHERE id = $1`, roleID).Scan(&roleTenantID); err != nil {
			writeJSONError(w, http.StatusNotFound, "role not found")
			return
		}
		if roleTenantID != "" && roleTenantID != tid {
			writeJSONError(w, http.StatusNotFound, "role not found")
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		if s.pool == nil {
			// (#859 R61) shape parity with the success leg (map, not bare
			// array) so clients parse one response shape for this endpoint.
			writeJSON(w, http.StatusOK, map[string]any{"permissions": []RoleRoutePermission{}, "total": 0})
			return
		}
		rows, err := s.pool.Query(r.Context(), `
			SELECT role_id::text, route_prefix, permission_level
			FROM role_route_permissions
			WHERE role_id = $1
			ORDER BY route_prefix
		`, roleID)
		if err != nil {
			// (#859 R61) a failed first query answered 200 [] - a DB outage
			// (e.g. 42501 on REVOKE SELECT) was indistinguishable from "role has
			// no permissions". #172 R69 fixed only the rows.Err() leg below;
			// this is the Query leg of the same drop=success family.
			writeJSONError(w, http.StatusInternalServerError, "failed to load role route permissions")
			return
		}
		defer rows.Close()

		perms := []RoleRoutePermission{}
		for rows.Next() {
			var p RoleRoutePermission
			if err := rows.Scan(&p.RoleID, &p.RoutePrefix, &p.PermissionLevel); err != nil {
				// (#859 R61) per-row scan failures were silently skipped - a
				// schema drift truncated the list while still reporting 200.
				writeJSONError(w, http.StatusInternalServerError, "failed to scan role route permissions")
				return
			}
			perms = append(perms, p)
		}
		if err := rows.Err(); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to load role route permissions") // (#172 R69)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"permissions": perms, "total": len(perms)})

	case http.MethodPut:
		if s.pool == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "database not available")
			return
		}

		// Check if role is a system role
		var roleKey string
		_ = s.pool.QueryRow(r.Context(), `SELECT key FROM roles WHERE id = $1`, roleID).Scan(&roleKey)
		if systemRoles[roleKey] {
			writeJSONError(w, http.StatusForbidden, "cannot modify system role permissions")
			return
		}
		// (#118 R49) INTEGRITY: route permissions for custom (non-system)
		// roles were persisted and echoed back here, but the gateway's RBAC
		// snapshot only loads system roles (rbac_dynamic.go WHERE
		// r.system_role = true) - nothing ever enforced these rows, giving
		// admins a false sense of security. Honest rejection until the
		// gateway supports tenant-role snapshots; use role_permissions
		// (fine-grained permission keys) for custom-role authorization.
		writeJSONError(w, http.StatusForbidden,
			"route permissions for custom roles are not enforced by the gateway; use role permissions instead")
		return

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleUserMePermissions returns the merged route permissions for the
// authenticated user (union of all assigned roles).
// GET /api/v1/users/me/permissions
func (s *HTTPServer) handleUserMePermissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}

	if s.pool == nil {
		// (#859 R61) the old comment claimed "admin sees everything" but
		// the code returns the same two profile permissions to everyone.
		// Honest description; behavior unchanged (nil-pool degraded mode).
		writeJSON(w, http.StatusOK, map[string]any{
			"permissions": []RoleRoutePermission{
				{RoutePrefix: "/dashboard", PermissionLevel: "read"},
				{RoutePrefix: "/profile", PermissionLevel: "read"},
			},
		})
		return
	}

	// Union of all role permissions for this user.
	// If multiple roles grant different levels for the same route, take the highest.
	rows, err := s.pool.Query(r.Context(), `
		SELECT rrp.route_prefix,
		       CASE
				WHEN MAX(CASE WHEN rrp.permission_level = 'admin' THEN 1 ELSE 0 END) = 1 THEN 'admin'
				WHEN MAX(CASE WHEN rrp.permission_level = 'write' THEN 1 ELSE 0 END) = 1 THEN 'write'
				ELSE 'read'
		       END AS max_level
		FROM role_route_permissions rrp
		JOIN user_roles ur ON ur.role_id = rrp.role_id
		WHERE ur.user_id = $1
		GROUP BY rrp.route_prefix
		ORDER BY rrp.route_prefix
	`, userIDStr)
	if err != nil {
		// (#859 R61) dead-code leg (handler currently unregistered - the
		// gateway routes /api/v1/users to identity) but fixed anyway: the
		// same drop=success shape as the roles leg above.
		writeJSONError(w, http.StatusInternalServerError, "failed to load user permissions")
		return
	}
	defer rows.Close()

	perms := []RoleRoutePermission{}
	for rows.Next() {
		var p RoleRoutePermission
		p.RoleID = userIDStr
		if err := rows.Scan(&p.RoutePrefix, &p.PermissionLevel); err != nil {
			// (#859 R61) silent row-skip, same read-side truncation shape.
			writeJSONError(w, http.StatusInternalServerError, "failed to scan user permissions")
			return
		}
		perms = append(perms, p)
	}
	if err := rows.Err(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load user permissions") // (#172 R69)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"permissions": perms,
		"total":       len(perms),
	})
}

// isPlatformAdmin checks if the roles header contains platform:admin or
// Platform Administrator using exact matching (not substring) to prevent
// bypass via crafted role names like "not-platform:admin".
func isPlatformAdmin(roles string) bool {
	for _, r := range strings.Split(roles, ",") {
		r = strings.TrimSpace(r)
		if r == "platform:admin" || r == "Platform Administrator" {
			return true
		}
	}
	return false
}
