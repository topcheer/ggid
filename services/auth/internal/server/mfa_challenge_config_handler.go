package server

import (
	"encoding/json"
	"net/http"
)

type MFAChallengeConfig struct {
	MethodPriority     []string `json:"method_priority"`
	RequireStepUpFor   []string `json:"require_step_up_for"`
	ChallengeFrequency string   `json:"challenge_frequency"`
	FallbackMethod     string   `json:"fallback_method"`
	GracePeriodMinutes int      `json:"grace_period_minutes"`
}

func (h *Handler) handleMFAChallengeConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := MFAChallengeConfig{
			MethodPriority:     []string{"webauthn", "totp", "sms", "email"},
			RequireStepUpFor:   []string{"admin:delete_user", "admin:modify_policy", "admin:reset_password", "billing:change_plan", "security:rotate_keys"},
			ChallengeFrequency: "threshold_minutes",
			FallbackMethod:     "totp",
			GracePeriodMinutes: 30,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req MFAChallengeConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#719) field bounds.
		if len(req.MethodPriority) > 16 || len(req.ChallengeFrequency) > 32 || len(req.FallbackMethod) > 32 {
			writeError(w, http.StatusBadRequest, "method_priority/frequency/fallback out of bounds")
			return
		}
		for _, m := range req.MethodPriority {
			if len(m) > 32 {
				writeError(w, http.StatusBadRequest, "method_priority entry exceeds 32 chars")
				return
			}
		}
		if len(req.RequireStepUpFor) > 32 {
			writeError(w, http.StatusBadRequest, "require_step_up_for exceeds 32 entries")
			return
		}
		for _, p := range req.RequireStepUpFor {
			if len(p) > 128 {
				writeError(w, http.StatusBadRequest, "require_step_up_for entry exceeds 128 chars")
				return
			}
		}
		if req.GracePeriodMinutes < 1 || req.GracePeriodMinutes > 1440 {
			writeError(w, http.StatusBadRequest, "grace_period_minutes must be within 1..1440")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
