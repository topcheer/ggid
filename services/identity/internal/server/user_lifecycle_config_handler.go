package server

import (
	"encoding/json"
	"net/http"
)

type UserLifecycleConfig struct {
	AutoDeactivateAfterDays int               `json:"auto_deactivate_after_days"`
	DormantDetectionRules   []string          `json:"dormant_detection_rules"`
	StageTransitions        map[string]string `json:"stage_transitions"`
	NotificationBeforeDays  int               `json:"notification_before_days"`
	PerRoleOverride         map[string]int    `json:"per_role_override"`
}

func (h *HTTPHandler) handleUserLifecycleConfig(w http.ResponseWriter, r *http.Request) {
	// (#713 R74 sa-39 P1-1) SECURITY: echo-only global config face -
	// previously ANY authenticated user could PUT (negative days, unbounded
	// arrays) and GET. Sibling canon: deprovisioning config gates the whole
	// handler (#95 R42); platform-admin only. Console has zero consumers
	// (verified) - wire-compatible tightening.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := UserLifecycleConfig{
			AutoDeactivateAfterDays: 180,
			DormantDetectionRules:   []string{"no_login_90d", "no_api_calls_90d", "no_session_90d"},
			StageTransitions: map[string]string{
				"active→dormant":        "no_activity_90d",
				"dormant→active":        "any_login",
				"dormant→suspended":     "no_activity_180d",
				"suspended→deactivated": "admin_confirm_30d",
				"pending→active":        "email_verified",
			},
			NotificationBeforeDays: 14,
			PerRoleOverride:        map[string]int{"admin": 90, "service": 365, "viewer": 120},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req UserLifecycleConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#713 R74 sa-39 P1-1) field bounds: zero validation previously
		// answered "updated" for anything (negative days, unbounded arrays).
		if req.AutoDeactivateAfterDays < 0 || req.AutoDeactivateAfterDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "auto_deactivate_after_days must be within 0..3650")
			return
		}
		if req.NotificationBeforeDays < 0 || req.NotificationBeforeDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "notification_before_days must be within 0..3650")
			return
		}
		if len(req.DormantDetectionRules) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many dormant_detection_rules (max 32)")
			return
		}
		for _, rule := range req.DormantDetectionRules {
			if len(rule) > 64 {
				writeJSONError(w, http.StatusBadRequest, "dormant_detection_rule entry too long (max 64)")
				return
			}
		}
		if len(req.StageTransitions) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many stage_transitions (max 32)")
			return
		}
		for k, v := range req.StageTransitions {
			if len(k) > 128 || len(v) > 128 {
				writeJSONError(w, http.StatusBadRequest, "stage_transitions entry too long (max 128)")
				return
			}
		}
		if len(req.PerRoleOverride) > 64 {
			writeJSONError(w, http.StatusBadRequest, "too many per_role_override entries (max 64)")
			return
		}
		for k, v := range req.PerRoleOverride {
			if len(k) > 128 {
				writeJSONError(w, http.StatusBadRequest, "per_role_override role too long (max 128)")
				return
			}
			if v < 0 || v > 3650 {
				writeJSONError(w, http.StatusBadRequest, "per_role_override days must be within 0..3650")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
