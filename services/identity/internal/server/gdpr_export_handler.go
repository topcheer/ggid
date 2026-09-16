package server

import "net/http"

func (h *HTTPHandler) handleGDPRExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#808 R42) This handler used to return a 202 with fully FABRICATED
	// data: a hardcoded export id, someone else's user id ("u-0342"), an
	// already-expired 2025 expiry, and invented per-category counts - while
	// a real implementation lives at /api/v1/users/{id}/data-export
	// (data_export_handler.go). A GDPR Art.15/20 export request that is
	// silently dropped while reporting acceptance is worse than an honest
	// failure: it poisons compliance audits. Honest 501 until this route is
	// wired to the real implementation (r23 precedent).
	writeJSONError(w, http.StatusNotImplemented,
		"GDPR export is not implemented on this route; use /api/v1/users/{id}/data-export")
}
