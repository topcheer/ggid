package server

import (
	"net/http"
	"strings"
)

// GET /api/v1/organizations/{id}/org-chart
func (h *HTTPHandler) handleOrgChart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		writeJSONError(w, http.StatusBadRequest, "organization id required")
		return
	}
	orgID := parts[3]
	_ = orgID
	// (#53 cluster, sa-125 landed R55) previously returned hardcoded
	// fake employees as 200 with no stub marker - unmarked fabricated
	// org data. Fail honestly until a real org source exists.
	writeJSONError(w, http.StatusNotImplemented, "org-chart is not implemented")
}
