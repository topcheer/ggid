package httpserver

import (
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

// GET /api/v1/policies/standing-access
// Queries real role assignments to identify standing (non-JIT) access
// to privileged resources. Returns roles with admin-level permissions
// that are assigned permanently (not time-bound).
func (s *HTTPServer) handleStandingAccess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	// Query real roles from DB
	roles, err := s.roleSvc.ListRoles(r.Context(), tc.TenantID, 1, 100)
	// (#474(C) R271) err was merged with len==0 -> a store outage served
	// a fabricated empty 200 'no roles found' (standing-privilege report
	// reads clean during an outage). Split: error fails honest 503
	// (R259/#468 sibling convention); a genuinely empty tenant keeps the
	// honest empty report.
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "role store unavailable") // (#618 R41) nested canon
		return
	}
	if len(roles) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"standing_access": []any{},
			"total":           0,
			"jit_recommended": 0,
			"generated_at":    time.Now().UTC().Format(time.RFC3339),
			"message":         "no roles found",
		})
		return
	}

	var access []map[string]any
	privilegedKeywords := []string{"admin", "write", "delete", "manage", "*"}

	// (#557 R319) one batched fetch instead of GetRolePermissions per role -
	// up to 100 sequential round-trips per report; the #191 R75 batch helper
	// groups by tenant under the hood.
	permsByRole, err := s.roleSvc.GetPermissionsForRoles(r.Context(), roles)
	if err != nil {
		// (#474(C) R271) bare continue dropped the role from the
		// report - understating standing privilege during an outage
		// is the dangerous direction for a security report. Fail
		// honest rather than emit an incomplete report.
		writeJSONError(w, http.StatusServiceUnavailable, "permissions store unavailable") // (#618 R41) nested canon
		return
	}

	for _, role := range roles {
		perms := permsByRole[role.ID]

		// Identify privileged permissions
		var privilegedPerms []string
		for _, p := range perms {
			resource := strings.ToLower(p.ResourceType)
			action := strings.ToLower(p.Action)
			for _, kw := range privilegedKeywords {
				if strings.Contains(resource, kw) || strings.Contains(action, kw) || action == "*" {
					privilegedPerms = append(privilegedPerms, p.ResourceType+":"+p.Action)
					break
				}
			}
		}

		if len(privilegedPerms) > 0 {
			access = append(access, map[string]any{
				"role_id":           role.ID.String(),
				"role_name":         role.Name,
				"role_key":          role.Key,
				"access_type":       "standing",
				"duration":          "permanent",
				"privileged_perms":  privilegedPerms,
				"perm_count":        len(privilegedPerms),
				"recommendation":    "convert_to_jit",
				"max_duration":      "4h",
				"approval_required": true,
			})
		}
	}

	if access == nil {
		access = []map[string]any{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"standing_access": access,
		"total":           len(access),
		"jit_recommended": len(access),
		"generated_at":    time.Now().UTC().Format(time.RFC3339),
	})
}
