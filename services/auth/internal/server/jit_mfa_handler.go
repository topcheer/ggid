package server

import (
	"encoding/json"
	"net/http"
)

// POST /api/v1/auth/mfa/jit-enroll — JIT MFA enrollment for high-risk users without MFA
//
// (#121 R51) SECURITY-INTEGRITY: this handler previously generated a real
// TOTP secret + enrollment token entirely in-memory and answered
// 200 {"status":"enrolled"} with ZERO store calls - and no verify endpoint
// or enrollment_id consumer exists anywhere, so the response fabricated a
// security success while implying MFA protection that never existed. It now
// fails honestly with 501; keep the risk-score gate + input validation.
// If productized later: persist via VerificationRepository.CreateToken
// (see registration_handler.go) and build the verify endpoint FIRST.
func (h *Handler) handleJITMFAEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID     string `json:"user_id"`
		RiskScore  int    `json:"risk_score"`
		FactorType string `json:"factor_type"` // optional, default totp
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.UserID == "" {
		writeError(w, http.StatusBadRequest, "user_id required")
		return
	}

	// Only enroll if risk is high enough
	if req.RiskScore < 50 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "not_required",
			"user_id":    req.UserID,
			"risk_score": req.RiskScore,
			"message":    "risk score below threshold — JIT enrollment not triggered",
		})
		return
	}

	writeError(w, http.StatusNotImplemented, "JIT MFA enrollment not implemented")
}
