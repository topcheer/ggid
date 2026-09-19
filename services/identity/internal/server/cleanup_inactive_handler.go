package server

import (
	"net/http"
	"strconv"
)

// POST /api/v1/users/cleanup-inactive?days=90
func (h *HTTPHandler) handleCleanupInactive(w http.ResponseWriter, r *http.Request) {
	// (#910/#911 R42) destructive user-lifecycle surface (disable/archive/
	// delete): the old body had NO in-service gate and fabricated
	// "completed" with hardcoded users u-103/u-087/u-045 for ANY input -
	// a "delete" that deleted nothing. A real implementation should reuse
	// the last_login_before filter (user_search_handler.go); platform-admin
	// gate + honest 501 first, days validation skeleton kept.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid days parameter")
		return
	}
	if days < 1 || days > 3650 {
		writeJSONError(w, http.StatusBadRequest, "days must be between 1 and 3650")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "inactive-user cleanup is not implemented")
}
