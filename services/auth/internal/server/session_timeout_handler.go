package server

import (
	"net/http"
	"strconv"
	"time"
)

// GET /api/v1/auth/session-timeout?risk_score=X
// Returns dynamic session timeout based on risk score:
// 0-29: 8h (low), 30-59: 4h (medium), 60-79: 1h (high), 80+: 15min (critical)
func (h *Handler) handleSessionTimeout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	riskStr := r.URL.Query().Get("risk_score")
	riskScore := 0
	if riskStr != "" {
		// (#487 R276) parse errors previously fell through to 0 = the
		// LOWEST risk tier = the LONGEST timeout (fail-open direction
		// for garbage input). Reject instead.
		n, aErr := strconv.Atoi(riskStr)
		if aErr != nil || n < 0 || n > 100 {
			writeError(w, http.StatusBadRequest, "risk_score must be an integer 0-100")
			return
		}
		riskScore = n
	}

	var timeoutSeconds int
	var riskLevel string

	switch {
	case riskScore < 30:
		timeoutSeconds = 8 * 3600
		riskLevel = "low"
	case riskScore < 60:
		timeoutSeconds = 4 * 3600
		riskLevel = "medium"
	case riskScore < 80:
		timeoutSeconds = 1 * 3600
		riskLevel = "high"
	default:
		timeoutSeconds = 15 * 60
		riskLevel = "critical"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"risk_score":       riskScore,
		"risk_level":       riskLevel,
		"timeout_seconds":  timeoutSeconds,
		"timeout_human":    (time.Duration(timeoutSeconds) * time.Second).String(),
		"policy":           "risk-based",
		"requires_step_up": riskScore >= 60,
	})
}
