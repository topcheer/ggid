package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// OrgRoleBinding links a user to a role within an organization context.
type OrgRoleBinding struct {
	ID        string    `json:"id"`
	OrgID     string    `json:"org_id"`
	UserID    string    `json:"user_id"`
	RoleID    string    `json:"role_id"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

var orgRoleBindings sync.Map // key: binding ID, value: *OrgRoleBinding

// POST /api/v1/organizations/{id}/role-bindings — bind role to user at org level.
// GET /api/v1/organizations/{id}/role-bindings — list org role bindings.
func (s *HTTPServer) handleOrgRoleBindings(w http.ResponseWriter, r *http.Request) {
	// Check for special sub-paths BEFORE UUID delegation
	if strings.HasSuffix(r.URL.Path, "/access-matrix") {
		s.handleAccessMatrix(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/access-report") {
		s.handleAccessReport(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/restructure") {
		s.handleOrgRestructure(w, r)
		return
	}
	if strings.Contains(r.URL.Path, "/teams/export") {
		s.handleTeamsExport(w, r)
		return
	}
	// If the path after /api/v1/organizations/ starts with a UUID, delegate to handleOrgByID
	// which handles sub-paths (tree, subtree, members, etc.)
	pathAfter := strings.TrimPrefix(r.URL.Path, "/api/v1/organizations/")
	parts := strings.SplitN(pathAfter, "/", 2)
	if len(parts) >= 1 && parts[0] != "" {
		// (#94 R41) role-bindings is handled HERE (ownership + admin gate
		// below), not by handleOrgByID - delegating it made the documented
		// POST/GET /organizations/{id}/role-bindings surface dead
		// ("unknown sub-path" 404).
		if _, err := uuid.Parse(parts[0]); err == nil && !strings.HasSuffix(pathAfter, "/role-bindings") {
			// It's a UUID — route to org CRUD handler (handles sub-paths too)
			r.URL.Path = "/api/v1/orgs/" + pathAfter
			s.handleOrgByID(w, r)
			return
		}
	}
	if strings.HasSuffix(r.URL.Path, "/members") {
		pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		orgUID, err := uuid.Parse(pathParts[3])
		if err != nil {
			// (#430 R222) a malformed org segment previously fell through as
			// uuid.Nil and queried members of the zero org - routing-shape
			// errors are 404s, not silent empty results.
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		s.handleOrgMembers(w, r, orgUID)
		return
	}
	// (#576 R27) a second access-matrix suffix dispatch here was
	// unreachable (entry already returned on the same suffix at the top
	// of this handler) - R41 merge residue, removed.

	// Extract org_id from path
	pathStr := strings.Trim(r.URL.Path, "/")
	pathParts := strings.Split(pathStr, "/")
	if len(pathParts) < 5 {
		writeJSONError(w, http.StatusBadRequest, "invalid path")
		return
	}
	orgID := pathParts[3] // api/v1/organizations/{id}/role-bindings

	// SECURITY: verify org belongs to caller's tenant (fail-closed)
	orgUUID, err := uuid.Parse(orgID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org id")
		return
	}
	if !s.checkOrgOwnership(w, r, orgUUID) {
		return
	}

	// (#94 R41) SECURITY: writing org role bindings is a privileged action.
	// Ownership alone let ANY tenant member POST/DELETE role assignments
	// (the gateway RBAC tables cover neither the /api/v1/organizations
	// alias nor this path). Mirror tenant_action_handler.go's hasScope gate.
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		scopes := r.Header.Get("X-Scopes")
		if !hasScope(scopes, "platform:admin") && !hasScope(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required to manage role bindings")
			return
		}
	}

	switch r.Method {
	case http.MethodPost:
		var req struct {
			UserID    string `json:"user_id"`
			RoleID    string `json:"role_id"`
			CreatedBy string `json:"created_by"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.UserID == "" || req.RoleID == "" {
			writeJSONError(w, http.StatusBadRequest, "user_id and role_id are required")
			return
		}
		// (#360 R170) arbitrary non-UUID strings used to be Stored as-is -
		// phantom authorization records (registry has zero enforcement
		// consumers today, but future ones may assume UUID shape).
		if _, err := uuid.Parse(req.UserID); err != nil {
			writeJSONError(w, http.StatusBadRequest, "user_id must be a valid UUID")
			return
		}
		if _, err := uuid.Parse(req.RoleID); err != nil {
			writeJSONError(w, http.StatusBadRequest, "role_id must be a valid UUID")
			return
		}

		binding := &OrgRoleBinding{
			ID: uuid.New().String(), OrgID: orgID,
			UserID: req.UserID, RoleID: req.RoleID,
			CreatedBy: req.CreatedBy, CreatedAt: time.Now().UTC(),
		}
		orgRoleBindings.Store(binding.ID, binding)
		writeJSON(w, http.StatusCreated, binding)

	case http.MethodGet:
		userID := r.URL.Query().Get("user_id")
		roleID := r.URL.Query().Get("role_id")

		result := []*OrgRoleBinding{}
		orgRoleBindings.Range(func(key, value any) bool {
			b := value.(*OrgRoleBinding)
			if b.OrgID != orgID {
				return true
			}
			if userID != "" && b.UserID != userID {
				return true
			}
			if roleID != "" && b.RoleID != roleID {
				return true
			}
			result = append(result, b)
			return true
		})
		writeJSON(w, http.StatusOK, map[string]any{"bindings": result, "count": len(result)})

	case http.MethodDelete:
		bindingID := r.URL.Query().Get("binding_id")
		if bindingID == "" {
			writeJSONError(w, http.StatusBadRequest, "binding_id is required")
			return
		}
		// (#360 R170) SECURITY: verify binding belongs to this org BEFORE
		// delete. The old LoadAndDelete-then-check sequence DESTROYED the
		// record from the global map even when the OrgID check then 404'd -
		// a same-tenant admin could delete ANOTHER org's binding by ID.
		// Load -> verify -> CompareAndDelete: the pointer-value comparison
		// closes the race window atomically (POST always stores a fresh
		// pointer, no ABA).
		val, ok := orgRoleBindings.Load(bindingID)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "binding not found")
			return
		}
		b := val.(*OrgRoleBinding)
		if b.OrgID != orgID {
			writeJSONError(w, http.StatusNotFound, "binding not found")
			return
		}
		if !orgRoleBindings.CompareAndDelete(bindingID, val) {
			// Raced: another request deleted it first.
			writeJSONError(w, http.StatusNotFound, "binding not found")
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
