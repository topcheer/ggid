package httpserver

import "net/http"

// GET  /api/v1/audit/compliance/evidence-expiry?days=30
// POST /api/v1/audit/compliance/evidence-refresh
// (#993 R70) HONEST 501: both legs previously fabricated compliance output —
// GET returned 3 hardcoded demo records (CC6.1/CC7.2/CC8.1 with frozen dates
// and days_until_expiry 3/8/13; the days param only echoed back), POST
// answered "refreshed" with refreshed_count=len(control_ids) without touching
// any storage (git history confirms a real implementation never existed).
// Same family as #990 (evidence verify-integrity): a real implementation
// needs tenant-scoped evidence-expiry persistence first. #984 precedent:
// fabricated compliance output gets an honest 501, not lies.
func (s *HTTPServer) handleEvidenceExpiry(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/audit/compliance/evidence-refresh" {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSONError(w, http.StatusNotImplemented, "evidence expiry refresh is not implemented — requires tenant-scoped evidence persistence")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "evidence expiry tracking is not implemented — requires tenant-scoped evidence persistence")
}
