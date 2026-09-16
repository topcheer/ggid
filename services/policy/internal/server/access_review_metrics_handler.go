package httpserver

import (
	"net/http"
	"time"
)

// GET /api/v1/policies/access-reviews/metrics?from=X&to=Y
// Returns campaign statistics: total, completion_rate, avg_review_time, decisions, overdue.
func (s *HTTPServer) handleAccessReviewMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from == "" {
		from = time.Now().UTC().AddDate(0, -1, 0).Format("2006-01-02")
	}
	if to == "" {
		to = time.Now().UTC().Format("2006-01-02")
	}

	// (#787 E1-residual R33) this entire payload was canned ("Simulated
	// campaign metrics"): 12 campaigns, 245 certifies, a 6-month trend -
	// zero repo calls. Same fabricated-data canon as batch-revoke.
	// 501 until real campaign metrics exist.
	_ = from
	_ = to
	writeJSONError(w, http.StatusNotImplemented, "access-review metrics are not implemented; no campaign aggregation source exists")
}
