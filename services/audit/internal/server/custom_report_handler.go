package httpserver

import (
	"encoding/json"
	"net/http"
)

// POST /api/v1/audit/reports/custom
//
// (#53 R63 batch) This route used to decode an arbitrary query spec and
// then return three LITERAL hardcoded rows ('admin'/'jsmith'/'mlee', dated
// 2026-07-12) with 200 - fabricated compliance-report data on a real route
// (same family as #150's CCM numbers). Per the honest-failure rule (real
// route + no real implementation = 501 + doc), the handler now validates
// the request shape and answers 501 until a real query engine exists.
func (s *HTTPServer) handleCustomReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var spec struct {
		Fields  []string       `json:"fields"`
		Filters map[string]any `json:"filters"`
		GroupBy string         `json:"group_by"`
		Sort    string         `json:"sort"`
		Format  string         `json:"format"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if spec.Format != "" && spec.Format != "json" && spec.Format != "csv" {
		writeJSONError(w, http.StatusBadRequest, "format must be json or csv")
		return
	}
	writeJSONError(w, http.StatusNotImplemented,
		"custom report generation is not implemented; use /api/v1/audit/events query parameters")
}
