package httpserver

import (
	"net/http"
)

// GET /api/v1/audit/query-metrics
//
// (#776 R502) canned numbers removed (avg 12.4ms, index_hit_rate 0.973,
// "slow queries" with pre-written suggestions): none of it was measured -
// there is no pg_stat_statements reader and no query-log table. DB tuning
// advice fabricated from constants is worse than none. 501 until a real
// source exists.
func (s *HTTPServer) handleQueryMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "query metrics collection is not implemented; no database statistics are available")
}
