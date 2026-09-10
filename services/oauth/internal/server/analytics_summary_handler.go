package server

import (
	"net/http"
)

// GET /api/v1/oauth/analytics/summary?from=X&to=Y
// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleAnalyticsSummary(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"analytics summary is not implemented; this endpoint previously returned fabricated demo data")
}
