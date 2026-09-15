package server

import (
	"encoding/json"
	"net/http"
)

type LockoutPolicyConfig struct {
	MaxFailedAttempts   int            `json:"max_failed_attempts"`
	LockoutDurationMins int            `json:"lockout_duration_minutes"`
	ProgressiveBackoff  bool           `json:"progressive_backoff"`
	PerEndpointConfig   map[string]int `json:"per_endpoint_config"`
	CaptchaTriggerAfter int            `json:"captcha_trigger_after"`
	AutoUnlockAfterMins int            `json:"auto_unlock_after"`
}

func (h *Handler) handleLockoutPolicyConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := LockoutPolicyConfig{
			MaxFailedAttempts:   5,
			LockoutDurationMins: 30,
			ProgressiveBackoff:  true,
			PerEndpointConfig: map[string]int{
				"/api/v1/auth/verify":     5,
				"/api/v1/auth/mfa/verify": 3,
				"/api/v1/oauth/token":     10,
			},
			CaptchaTriggerAfter: 3,
			AutoUnlockAfterMins: 30,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req LockoutPolicyConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#719) field bounds.
		if req.MaxFailedAttempts < 1 || req.MaxFailedAttempts > 1000 ||
			req.LockoutDurationMins < 1 || req.LockoutDurationMins > 1440 ||
			req.CaptchaTriggerAfter < 0 || req.CaptchaTriggerAfter > 1000 ||
			req.AutoUnlockAfterMins < 0 || req.AutoUnlockAfterMins > 1440 {
			writeError(w, http.StatusBadRequest, "lockout values out of range (attempts 1..1000, duration 1..1440, captcha 0..1000, unlock 0..1440)")
			return
		}
		if len(req.PerEndpointConfig) > 64 {
			writeError(w, http.StatusBadRequest, "per_endpoint_config exceeds 64 entries")
			return
		}
		for k, v := range req.PerEndpointConfig {
			if len(k) > 128 || v < 1 || v > 1000 {
				writeError(w, http.StatusBadRequest, "per_endpoint_config entry out of bounds")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
