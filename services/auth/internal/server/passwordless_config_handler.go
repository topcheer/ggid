package server

import (
	"encoding/json"
	"net/http"
)

type PasswordlessConfig struct {
	EnabledMethods      []string          `json:"enabled_methods"`
	MagicLinkExpiryMins int               `json:"magic_link_expiry_minutes"`
	PasskeyRPID         string            `json:"passkey_rp_id"`
	WebAuthnTimeout     int               `json:"webauthn_timeout_seconds"`
	FallbackToPassword  bool              `json:"fallback_to_password"`
	PerRoleRequirement  map[string]string `json:"per_role_requirement"`
}

func (h *Handler) handlePasswordlessConfig(w http.ResponseWriter, r *http.Request) {
	// (#716 R75 sa-43 residue) platform-global echo config (and this family's
	// strongest echo - the PUT body is echoed back whole) - whole-handler
	// platform:admin gate, #713 R74 canon; scope match reuses the local
	// hasAuthScope helper (#94/#214/#463 family).
	if !hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin") {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := PasswordlessConfig{
			EnabledMethods:      []string{"magic_link", "passkey", "webauthn", "biometric"},
			MagicLinkExpiryMins: 10,
			PasskeyRPID:         "ggid.example.com",
			WebAuthnTimeout:     60,
			FallbackToPassword:  true,
			PerRoleRequirement: map[string]string{
				"admin":     "webauthn",
				"developer": "passkey",
				"viewer":    "magic_link",
				"service":   "passkey",
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req PasswordlessConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#716 R75) PUT field bounds (echoed back whole - cap the echo).
		if len(req.EnabledMethods) > 16 {
			writeError(w, http.StatusBadRequest, "too many enabled_methods (max 16)")
			return
		}
		for _, m := range req.EnabledMethods {
			if len(m) > 64 {
				writeError(w, http.StatusBadRequest, "enabled_method too long (max 64)")
				return
			}
		}
		if req.MagicLinkExpiryMins < 1 || req.MagicLinkExpiryMins > 1440 {
			writeError(w, http.StatusBadRequest, "magic_link_expiry_minutes must be within 1..1440")
			return
		}
		if len(req.PasskeyRPID) > 255 {
			writeError(w, http.StatusBadRequest, "passkey_rp_id too long (max 255)")
			return
		}
		if req.WebAuthnTimeout < 1 || req.WebAuthnTimeout > 600 {
			writeError(w, http.StatusBadRequest, "webauthn_timeout_seconds must be within 1..600")
			return
		}
		if len(req.PerRoleRequirement) > 64 {
			writeError(w, http.StatusBadRequest, "too many per_role_requirement entries (max 64)")
			return
		}
		for k, v := range req.PerRoleRequirement {
			if len(k) > 128 || len(v) > 64 {
				writeError(w, http.StatusBadRequest, "per_role_requirement entry too long (key 128, value 64)")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
