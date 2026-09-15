package server

import (
	"encoding/json"
	"net/http"
)

type IdentityRiskScoringConfig struct {
	RiskFactors      []string           `json:"risk_factors"`
	Weights          map[string]float64 `json:"weights"`
	Thresholds       map[string]float64 `json:"thresholds"`
	ActionMapping    map[string]string  `json:"action_mapping"`
	AdaptiveLearning bool               `json:"adaptive_learning"`
}

func (h *HTTPHandler) handleIdentityRiskScoringConfig(w http.ResponseWriter, r *http.Request) {
	// (#713 R74 sa-39 P1-1) SECURITY: same canon as user-lifecycle config
	// above - whole-handler platform-admin gate + PUT field bounds.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := IdentityRiskScoringConfig{
			RiskFactors:      []string{"login_location", "device_fingerprint", "time_anomaly", "failed_attempts"},
			Weights:          map[string]float64{"login_location": 0.25, "device_fingerprint": 0.30, "time_anomaly": 0.20, "failed_attempts": 0.25},
			Thresholds:       map[string]float64{"low": 0.3, "medium": 0.5, "high": 0.7, "critical": 0.9},
			ActionMapping:    map[string]string{"low": "challenge", "medium": "challenge", "high": "block", "critical": "block+notify"},
			AdaptiveLearning: true,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req IdentityRiskScoringConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#713 R74 sa-39 P1-1) field bounds: weights/thresholds are
		// fractions (GET defaults sum to 1); arrays/maps capped.
		if len(req.RiskFactors) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many risk_factors (max 32)")
			return
		}
		for _, f := range req.RiskFactors {
			if len(f) > 64 {
				writeJSONError(w, http.StatusBadRequest, "risk_factor entry too long (max 64)")
				return
			}
		}
		if len(req.Weights) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many weights (max 32)")
			return
		}
		for k, v := range req.Weights {
			if len(k) > 64 || v < 0 || v > 1 {
				writeJSONError(w, http.StatusBadRequest, "weights entries must be within 0..1 (key max 64)")
				return
			}
		}
		if len(req.Thresholds) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many thresholds (max 32)")
			return
		}
		for k, v := range req.Thresholds {
			if len(k) > 64 || v < 0 || v > 1 {
				writeJSONError(w, http.StatusBadRequest, "thresholds entries must be within 0..1 (key max 64)")
				return
			}
		}
		if len(req.ActionMapping) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many action_mapping entries (max 32)")
			return
		}
		for k, v := range req.ActionMapping {
			if len(k) > 64 || len(v) > 128 {
				writeJSONError(w, http.StatusBadRequest, "action_mapping entry too long (key 64, value 128)")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
