package server

import (
	"encoding/json"
	"net/http"
	"time"
)

// (#417 R215) the write-only adaptiveDecisions cache was removed - it had
// zero readers and no eviction (attacker-keyed unbounded growth).

type adaptiveMFAResult struct {
	Required    bool      `json:"required"`
	FactorType  string    `json:"factor_type"`
	Reason      string    `json:"reason"`
	Score       int       `json:"risk_score"`
	EvaluatedAt time.Time `json:"evaluated_at"`
}

// POST /api/v1/auth/adaptive-mfa/evaluate
// Body: {"risk_score": 45, "user_id": "...", "device_trust": "trusted", "has_mfa": true}
func (h *Handler) handleAdaptiveMFA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		RiskScore   int    `json:"risk_score"`
		UserID      string `json:"user_id"`
		DeviceTrust string `json:"device_trust"`
		HasMFA      bool   `json:"has_mfa"`
		NewDevice   bool   `json:"new_device"`
		NewLocation bool   `json:"new_location"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// (#417 R215 + #458 R246) owner-or-admin gate: user_id previously
	// arrived from the body unchecked. Cross-user evaluation over a store
	// with ZERO tenant attribution is platform-only (tenant:admin is not
	// global - #454 family); the owner identity must come from verified
	// claims, not the spoofable X-User-ID header (#455 class).
	claims, cerr := h.parseTokenFromHeader(r)
	if cerr != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	claimsUID, uerr := userIDFromClaims(claims)
	if uerr != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	if claimsUID.String() != req.UserID && !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "owner or platform admin scope required")
		return
	}
	// (#417 R215) cap the attacker-controlled map/PG key.
	if len(req.UserID) > 64 {
		writeError(w, http.StatusBadRequest, "user_id too long")
		return
	}

	// Decision matrix
	var result adaptiveMFAResult
	result.Score = req.RiskScore

	switch {
	case req.RiskScore >= 70:
		result.Required = true
		result.FactorType = "webauthn"
		result.Reason = "critical_risk_score"
	case req.RiskScore >= 40:
		result.Required = true
		result.FactorType = "totp"
		result.Reason = "high_risk_score"
	case req.NewDevice:
		result.Required = true
		result.FactorType = "totp"
		result.Reason = "new_device"
	case req.NewLocation:
		result.Required = true
		result.FactorType = "sms"
		result.Reason = "new_location"
	case req.DeviceTrust == "untrusted":
		result.Required = true
		result.FactorType = "totp"
		result.Reason = "untrusted_device"
	default:
		result.Required = false
		result.FactorType = ""
		result.Reason = "low_risk_trusted_context"
	}

	if !req.HasMFA && result.Required {
		result.FactorType = "totp"
		result.Reason += "_no_webauthn"
	}

	result.EvaluatedAt = time.Now().UTC()

	// (#417 R215) the in-memory adaptiveDecisions map had zero readers
	// anywhere in the repo (verified by grep) and no eviction - an
	// attacker-keyed unbounded growth vector. Dropped; the PG
	// write-through below is the persistent record.

	// PG write-through (#167 R67): this DB write used to run INSIDE the
	// global critical section - every user's MFA evaluation serialized
	// behind DB latency (R65 CCM same shape).
	if h.memMapRepo != nil {
		data, _ := json.Marshal(result)
		var m map[string]any
		json.Unmarshal(data, &m)
		h.memMapRepo.StoreJSON(r.Context(), "auth_adaptive_mfa_decisions", req.UserID, m)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"required":     result.Required,
		"factor_type":  result.FactorType,
		"reason":       result.Reason,
		"risk_score":   result.Score,
		"user_id":      req.UserID,
		"evaluated_at": result.EvaluatedAt.Format(time.RFC3339),
	})
}
