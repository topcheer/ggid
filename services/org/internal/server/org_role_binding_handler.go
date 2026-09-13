package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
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

// (#578 R27) the process-local sync.Map store was replaced by the
// OrgRoleBindingStore seam (PG in production, migration 069).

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
		// (#578 R27) durable store (069); unwired backend fails honestly
		// instead of a vanishing 201 (R278 convention).
		tid := s.getTenantID(r) // verified non-Nil by checkOrgOwnership above
		if s.roleBindingStore == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "role binding store unavailable")
			return
		}
		if err := s.roleBindingStore.Create(r.Context(), tid, orgUUID, binding); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to persist role binding")
			return
		}
		writeJSON(w, http.StatusCreated, binding)

	case http.MethodGet:
		userID := r.URL.Query().Get("user_id")
		roleID := r.URL.Query().Get("role_id")
		// (#581 R28 sa-53) shape errors are 400s, not Postgres cast 500s;
		// POST already validates its body fields the same way.
		if userID != "" {
			if _, err := uuid.Parse(userID); err != nil {
				writeJSONError(w, http.StatusBadRequest, "user_id must be a valid UUID")
				return
			}
		}
		if roleID != "" {
			if _, err := uuid.Parse(roleID); err != nil {
				writeJSONError(w, http.StatusBadRequest, "role_id must be a valid UUID")
				return
			}
		}

		tid := s.getTenantID(r) // verified non-Nil by checkOrgOwnership above
		result := []*OrgRoleBinding{}
		if s.roleBindingStore != nil {
			var err error
			result, err = s.roleBindingStore.List(r.Context(), tid, orgUUID, userID, roleID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list role bindings")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"bindings": result, "count": len(result)})

	case http.MethodDelete:
		// (#360 R170 heritage) the binding must belong to THIS org or the
		// delete is a 404. The old Load->verify->CompareAndDelete dance on
		// the global map became an atomic SQL predicate: DELETE ... WHERE
		// id AND tenant_id AND org_id; zero rows affected = 404 with the
		// record (if any) untouched.
		bindingID := r.URL.Query().Get("binding_id")
		if bindingID == "" {
			writeJSONError(w, http.StatusBadRequest, "binding_id is required")
			return
		}
		if _, err := uuid.Parse(bindingID); err != nil {
			writeJSONError(w, http.StatusBadRequest, "binding_id must be a valid UUID")
			return
		}
		tid := s.getTenantID(r) // verified non-Nil by checkOrgOwnership above
		if s.roleBindingStore == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "role binding store unavailable")
			return
		}
		deleted, err := s.roleBindingStore.Delete(r.Context(), tid, orgUUID, bindingID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to delete role binding")
			return
		}
		if !deleted {
			writeJSONError(w, http.StatusNotFound, "binding not found")
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
