package server

import (
	"encoding/json"
	"net/http"
)

type SessionBindingConfig struct {
	BindingMethod           string            `json:"binding_method"`
	PerApplicationBinding   map[string]string `json:"per_application_binding"`
	BindingRotationPolicy   string            `json:"binding_rotation_policy"`
	SessionHijackProtection bool              `json:"session_hijack_protection"`
	FallbackMethod          string            `json:"fallback_method"`
}

func (h *Handler) handleSessionBindingConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := SessionBindingConfig{
			BindingMethod:           "DPoP",
			PerApplicationBinding:   map[string]string{"admin-console": "mTLS", "mobile-app": "cookie", "api-client": "DPoP"},
			BindingRotationPolicy:   "rotate_on_reauth",
			SessionHijackProtection: true,
			FallbackMethod:          "cookie",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req SessionBindingConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#719) field bounds.
		if len(req.BindingMethod) > 64 || len(req.BindingRotationPolicy) > 64 || len(req.FallbackMethod) > 64 {
			writeError(w, http.StatusBadRequest, "binding method fields exceed 64 chars")
			return
		}
		if len(req.PerApplicationBinding) > 64 {
			writeError(w, http.StatusBadRequest, "per_application_binding exceeds 64 entries")
			return
		}
		for k, v := range req.PerApplicationBinding {
			if len(k) > 128 || len(v) > 64 {
				writeError(w, http.StatusBadRequest, "per_application_binding entry out of bounds")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
