package server

import (
	"net/http"
)

// GET /api/v1/auth/anomaly/detect
// (#999 R72) HONEST 501: this endpoint previously returned 5 hardcoded
// anomaly events (ae-001..ae-005, off_hours_login / impossible_travel /
// new_device / unusual_resource_access / credential_stuffing_burst) and -
// the worst part - fabricated `auto_actions_taken`: "forced_mfa_challenge:
// u-0342", "session_terminated: u-0517", "rate_limit_applied: u-0420".
// Claiming security remedies were executed (forced MFA, session
// termination, rate limiting) that never happened is more severe than
// fabricating detection data: an operator reading the response believes
// containment already occurred. No analysis ran and no actions were
// taken. A real implementation needs wiring to the audit/risk engines
// plus an executed-actions ledger.
// #984/#990/#993 precedent: fabricated output gets an honest 501, not lies.
func (h *Handler) handleAnomalyDetect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeError(w, http.StatusNotImplemented,
		"anomaly detection is not implemented - requires wiring to the risk/audit engines and an executed-actions ledger")
}
