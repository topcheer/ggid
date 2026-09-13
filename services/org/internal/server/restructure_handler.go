package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// POST /api/v1/orgs/{id}/restructure
// Body: { "department_id": "dept-3", "new_parent_id": "dept-1" }
// Moves department under new parent, cascades path updates, prevents cycles.
func (s *HTTPServer) handleOrgRestructure(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#214 R84 follow-up, sa-59) structural mutation: admin scope required
	if !s.requireOrgAdmin(w, r) {
		return
	}

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		writeJSONError(w, http.StatusBadRequest, "invalid path")
		return
	}
	orgIDStr := parts[3]
	orgID, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org id")
		return
	}

	var req struct {
		DepartmentID string `json:"department_id"`
		NewParentID  string `json:"new_parent_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.DepartmentID == "" || req.NewParentID == "" {
		writeJSONError(w, http.StatusBadRequest, "department_id and new_parent_id required")
		return
	}

	deptID, err := uuid.Parse(req.DepartmentID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid department_id")
		return
	}
	newParentID, err := uuid.Parse(req.NewParentID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid new_parent_id")
		return
	}

	// Prevent cycle: department can't be moved under itself
	if deptID == newParentID {
		writeJSONError(w, http.StatusBadRequest, "cannot move department under itself — cycle detected")
		return
	}

	// SECURITY: verify org belongs to caller's tenant (fail-closed)
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	// Fetch the department being moved
	dept, err := s.deptSvc.Get(r.Context(), deptID, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Fetch the new parent department to compute new path
	newParent, err := s.deptSvc.Get(r.Context(), newParentID, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// SECURITY: verify both departments belong to the same org
	if dept.OrgID != orgID || newParent.OrgID != orgID {
		writeJSONError(w, http.StatusBadRequest, "departments must belong to the specified organization")
		return
	}

	// Cycle check: ensure newParent is not a descendant of dept
	if pathContains(newParent.Path, dept.Path) {
		writeJSONError(w, http.StatusBadRequest, "cannot move department under its own descendant — cycle detected")
		return
	}

	// Save old path BEFORE updating for cascade
	oldPath := dept.Path

	// Update the department's parent and path
	dept.ParentID = &newParentID
	// (#83 R37) ltree labels cannot contain dashes - Create() sanitizes the
	// UUID (underscores); the move path must do the same or every restructure
	// 500s on the cast.
	newPath := newParent.Path + "." + strings.ReplaceAll(deptID.String(), "-", "_")
	dept.Path = newPath

	if _, err := s.deptSvc.Update(r.Context(), dept, s.getTenantID(r)); err != nil {
		writeServiceError(w, err)
		return
	}

	// Cascade: update paths for all child departments using old→new prefix
	if err := s.deptSvc.UpdateChildPaths(r.Context(), oldPath, newPath); err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "completed",
		"org_id":          orgIDStr,
		"moved_dept":      req.DepartmentID,
		"new_parent":      req.NewParentID,
		"new_path":        dept.Path,
		"cascade_updates": "all child departments path updated",
		"cycle_check":     "passed",
		"updated_at":      time.Now().UTC().Format(time.RFC3339),
	})
}

// pathContains checks if childPath is an ancestor of parentPath (i.e., parentPath starts with childPath).
// In ltree, if dept.Path is an ancestor, then newParent.Path will start with dept.Path.
func pathContains(parentPath, childPath string) bool {
	if parentPath == childPath {
		return true
	}
	return strings.HasPrefix(parentPath, childPath+".")
}
