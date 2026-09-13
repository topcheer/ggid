package httpserver

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// GET /api/v1/organizations/{id}/access-matrix
// (#576 R27) was: dispatched before the sibling gates in
// handleOrgRoleBindings and answered any org UUID with a fabricated grid
// (cells formula, no DB). Now gate-first per the #372 R179 convention
// (requireTenant + checkOrgOwnership + uuid.Parse) and honest: no real
// access-matrix store exists, so an authorized caller gets an empty
// matrix instead of invented numbers.
func (s *HTTPServer) handleAccessMatrix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Gate first: parse + ownership before anything else.
	orgID := pathSegment(r, 3)
	orgUID, err := uuid.Parse(orgID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid organization id")
		return
	}
	if !s.checkOrgOwnership(w, r, orgUID) {
		return
	}
	// No backing store exists for the access matrix; return an honest
	// empty shape rather than fabricated cells (#576, #53 exemplar).
	writeJSON(w, http.StatusOK, map[string]any{
		"org_id":      orgUID.String(),
		"departments": []string{},
		"roles":       []string{},
		"grid":        []map[string]any{},
	})
}

// pathSegment returns the n-th '/'-delimited segment of a trimmed path.
func pathSegment(r *http.Request, n int) string {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) > n {
		return parts[n]
	}
	return ""
}
