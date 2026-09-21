package server

import (
	"net/http"
	"strings"
)

// GET /api/v1/users/{id}/timeline?from=X&to=Y&page=1&limit=50
func (h *HTTPHandler) handleUserTimeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Extract user_id from path (kept so malformed paths stay 400 rather
	// than diverging from the router contract).
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		writeJSONError(w, http.StatusBadRequest, "user_id required")
		return
	}

	// (#1000 R77) fabricated-output family round 4: this handler used to
	// answer 8 hardcoded demo events ("login" from 192.168.1.50 on
	// Chrome/macOS, role_assigned developer, mfa_verified totp, ...) with
	// generated_at=now and the caller's user_id/from/to echoed back, as
	// if a real activity feed ran behind the owner-or-admin gate
	// (#814 R44). Nothing behind the gate ever read a data source, yet
	// the console timeline pages rendered the fabricated history for real
	// users (the #750 client-side honest-failure guard only fires on
	// non-2xx, so a 200 fabricated body sailed straight through it).
	// Honest 501 per the #999 canon: per-user activity events live in
	// the audit service, and wiring that feed is future work.
	writeJSONError(w, http.StatusNotImplemented, "user timeline is not implemented in identity; per-user activity events live in the audit service (see issue #1000)")
}
