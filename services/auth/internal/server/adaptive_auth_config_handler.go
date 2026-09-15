package server

import (
	"encoding/json"
	"net/http"
)

type AdaptiveAuthConfig struct {
	RiskThresholdMatrix map[string]string  `json:"risk_threshold_matrix"`
	SignalWeights       map[string]float64 `json:"signal_weights"`
	StepUpTriggers      []string           `json:"step_up_triggers"`
	OverridePerRole     map[string]string  `json:"override_per_role"`
}

func (h *Handler) handleAdaptiveAuthConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := AdaptiveAuthConfig{
			RiskThresholdMatrix: map[string]string{
				"low":      "password",
				"medium":   "otp",
				"high":     "webauthn",
				"critical": "deny",
			},
			SignalWeights: map[string]float64{
				"geo_velocity":       0.25,
				"ip_reputation":      0.20,
				"device_familiarity": 0.20,
				"time_anomaly":       0.15,
				"failed_attempts":    0.10,
				"impossible_travel":  0.10,
			},
			StepUpTriggers: []string{
				"new_ip_address",
				"new_device",
				"sensitive_action: admin_console",
				"sensitive_action: delete_user",
				"sensitive_action: modify_policy",
				"impossible_travel_detected",
			},
			OverridePerRole: map[string]string{
				"admin":   "high_threshold: webauthn",
				"auditor": "medium_threshold: otp",
				"service": "always_deny_if_medium",
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req AdaptiveAuthConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#719) field bounds.
		if len(req.RiskThresholdMatrix) > 64 || len(req.SignalWeights) > 64 || len(req.OverridePerRole) > 64 {
			writeError(w, http.StatusBadRequest, "matrix/weights/override maps exceed 64 entries")
			return
		}
		for k, v := range req.RiskThresholdMatrix {
			if len(k) > 128 || len(v) > 128 {
				writeError(w, http.StatusBadRequest, "risk_threshold_matrix entry out of bounds")
				return
			}
		}
		for k, v := range req.SignalWeights {
			if len(k) > 128 || v < 0 || v > 1 {
				writeError(w, http.StatusBadRequest, "signal_weights entry out of bounds (0..1)")
				return
			}
		}
		for k, v := range req.OverridePerRole {
			if len(k) > 128 || len(v) > 128 {
				writeError(w, http.StatusBadRequest, "override_per_role entry out of bounds")
				return
			}
		}
		if len(req.StepUpTriggers) > 32 {
			writeError(w, http.StatusBadRequest, "step_up_triggers exceeds 32 entries")
			return
		}
		for _, t := range req.StepUpTriggers {
			if len(t) > 64 {
				writeError(w, http.StatusBadRequest, "step_up_triggers entry exceeds 64 chars")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
