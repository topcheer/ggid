package server

import (
	"net/http"
)

// GET /api/v1/oauth/introspection/stats
//
// (#864 R65) previously un-gated AND fabricated: the only writer of the
// former store was a hard-coded mock (15420 requests, clients c-001..c-005)
// posing as real telemetry. Retired per the #53 batch-4 precedent
// (token_revocation_stats): admin gate + honest 501 until a real
// introspection metrics store exists.
func handleIntrospectionStats(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"introspection statistics is not implemented; this endpoint previously returned fabricated demo data")
}
