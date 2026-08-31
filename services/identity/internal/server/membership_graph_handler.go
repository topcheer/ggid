package server

import (
	"net/http"
	"strings"
)

// GET /api/v1/identity/groups/{id}/membership-graph
func (h *HTTPHandler) handleMembershipGraph(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	groupID := strings.TrimPrefix(r.URL.Path, "/api/v1/identity/groups/")
	groupID = strings.TrimSuffix(groupID, "/membership-graph")
	groupID = strings.TrimSuffix(groupID, "/")
	if groupID == "" {
		writeJSONError(w, http.StatusBadRequest, "group ID is required")
		return
	}

	// (#53 cluster, sa-131 landed R55) previously returned a static
	// fabricated membership graph for ANY group id across tenants with
	// no store call. Fail honestly until a real graph source exists.
	writeJSONError(w, http.StatusNotImplemented, "membership-graph is not implemented")
}
