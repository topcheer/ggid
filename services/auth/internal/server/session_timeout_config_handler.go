package server

import (
	"encoding/json"
	"net/http"
)

type SessionTimeoutConfig struct {
	IdleTimeoutMinutes   int            `json:"idle_timeout_minutes"`
	AbsoluteTimeoutHours int            `json:"absolute_timeout_hours"`
	WarningBeforeMinutes int            `json:"warning_before_minutes"`
	PerRoleOverride      map[string]int `json:"per_role_override"`
	GracePeriodOnMobile  int            `json:"grace_period_on_mobile_minutes"`
	EnforceOnMobile      bool           `json:"enforce_on_mobile"`
}

func (h *Handler) handleSessionTimeoutConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76 sa-44 F1) whole-handler platform:admin gate per the
	// #713/#716 canon - the PUT arm echoed the decoded config back as
	// "updated" with zero scope check (any authenticated user).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := SessionTimeoutConfig{
			IdleTimeoutMinutes:   30,
			AbsoluteTimeoutHours: 8,
			WarningBeforeMinutes: 5,
			PerRoleOverride: map[string]int{
				"admin":   15,
				"viewer":  120,
				"service": 480,
			},
			GracePeriodOnMobile: 60,
			EnforceOnMobile:     false,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req SessionTimeoutConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#719) field bounds before echoing back.
		if req.IdleTimeoutMinutes < 1 || req.IdleTimeoutMinutes > 1440 ||
			req.AbsoluteTimeoutHours < 1 || req.AbsoluteTimeoutHours > 720 ||
			req.WarningBeforeMinutes < 0 || req.WarningBeforeMinutes > 1440 ||
			req.GracePeriodOnMobile < 0 || req.GracePeriodOnMobile > 1440 {
			writeError(w, http.StatusBadRequest, "timeout values out of range (minutes 1..1440, hours 1..720, warning/grace 0..1440)")
			return
		}
		if len(req.PerRoleOverride) > 64 {
			writeError(w, http.StatusBadRequest, "per_role_override exceeds 64 entries")
			return
		}
		for k, v := range req.PerRoleOverride {
			if len(k) > 128 || v < 1 || v > 1440 {
				writeError(w, http.StatusBadRequest, "per_role_override entry out of bounds")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
