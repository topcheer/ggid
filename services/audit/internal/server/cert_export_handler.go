package httpserver

import (
	"net/http"
)

// GET /api/v1/audit/compliance/cert-export?framework=X&format=json
// Exports compliance certification report.
func (s *HTTPServer) handleCertExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#130 R54) previously returned a fully fabricated certification
	// (hardcoded auditor identity/opinion/score, invented evidence
	// counts, framework param only relabeled the report_id) - a
	// submittable compliance document with zero store calls. Fail
	// honestly until a real certification source exists.
	writeJSONError(w, http.StatusNotImplemented, "cert export is not implemented")
	_ = r
}
