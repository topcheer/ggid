package server

import (
	"encoding/json"
	"net/http"
)

type BruteForceConfig struct {
	MaxFailedAttempts      int            `json:"max_failed_attempts"`
	LockoutDurationMinutes int            `json:"lockout_duration_minutes"`
	ProgressiveBackoff     bool           `json:"progressive_backoff"`
	PerEndpointOverrides   map[string]int `json:"per_endpoint_overrides"`
	IPAllowlist            []string       `json:"ip_allowlist"`
	CaptchaTriggerAfter    int            `json:"captcha_trigger_after"`
	AutoUnlockAfterMinutes int            `json:"auto_unlock_after"`
}

func (h *Handler) handleBruteForceConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		result := BruteForceConfig{
			MaxFailedAttempts:      5,
			LockoutDurationMinutes: 30,
			ProgressiveBackoff:     true,
			PerEndpointOverrides: map[string]int{
				"/api/v1/auth/verify":     5,
				"/api/v1/auth/mfa/verify": 3,
				"/api/v1/oauth/token":     10,
			},
			IPAllowlist:            []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
			CaptchaTriggerAfter:    3,
			AutoUnlockAfterMinutes: 30,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		// (#53 batch-4 R241 sa-114) this PUT was a fabricated write: it
		// echoed the decoded request back as {"status":"updated"} with zero
		// persistence - an admin believed brute-force thresholds were
		// reconfigured when nothing changed. There is no backing store for
		// brute-force config yet, so the honest response is 501 until one
		// is wired (tracked under #53).
		writeError(w, http.StatusNotImplemented, "brute-force configuration persistence is not implemented")
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
