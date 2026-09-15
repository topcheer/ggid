package httpserver

import (
	"net/http"
)

// GET /api/v1/org/cost-centers
//
// (#710 R73) this face previously served hardcoded seed data (d-001
// Engineering 83.3% utilization, etc.) as if it were real per-department
// cost analytics. No cost/usage data primitive exists in the org service,
// and no consumer relies on the fabricated payload (console fetches
// none - verified). Honest 501 per the fake-API canon; openapi.yaml
// synced.
func (s *HTTPServer) handleCostCenters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "cost-center analytics not implemented")
}
