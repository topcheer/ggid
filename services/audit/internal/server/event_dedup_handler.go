package httpserver

import (
	"encoding/json"
	"net/http"
	"time"
)

// POST /api/v1/audit/events/deduplicate
// Body: {"start_time": "...", "end_time": "...", "strategy": "exact|fuzzy"}
// Deduplicates events within the specified time range.
func (s *HTTPServer) handleEventDeduplicate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		StartTime string `json:"start_time"`
		EndTime   string `json:"end_time"`
		Strategy  string `json:"strategy"`
		TenantID  string `json:"tenant_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	validStrategies := map[string]bool{"exact": true, "fuzzy": true, "semantic": true}
	if !validStrategies[req.Strategy] {
		req.Strategy = "exact"
	}
	if req.StartTime == "" {
		req.StartTime = time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	}
	if req.EndTime == "" {
		req.EndTime = time.Now().UTC().Format(time.RFC3339)
	}

	// (#601 R34) the previous arm fabricated hardcoded counts
	// (originalCount=15420, removedCount=3120 plus three per-type
	// examples), appended them to an in-memory store, and answered 200
	// "events removed" - fabricated success in the audit-integrity
	// product itself. No dedup executor exists; fail honestly per the
	// 501-canon instead of inventing numbers.
	_ = req
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error": "event deduplication executor is not implemented; no events were removed or modified",
	})
	return
}
