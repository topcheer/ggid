package httpserver

import (
	"net/http"
	"time"
)

// GET /api/v1/audit/aggregations/daily?from=X&to=Y&tenant_id=Z
//
// (#754 R33) this used to synthesize 30 zero-filled buckets plus a note
// claiming a "materialized view for N days" - no DB access, no aggregation.
// Zero data presented as a real window is fabricated data (same canon as the
// #750/#776 sibling faces). 501 until a real aggregation source exists.
func (s *HTTPServer) handleDailyAggregations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_ = time.Now // keep the import shape stable for the future real implementation
	writeJSONError(w, http.StatusNotImplemented, "daily aggregation is not implemented; no materialized aggregation source is available")
}
