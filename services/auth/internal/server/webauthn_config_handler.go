package server

import (
	"encoding/json"
	"net/http"
)

type WebAuthnConfig struct {
	RPID                   string            `json:"rp_id"`
	RPName                 string            `json:"rp_name"`
	Origin                 string            `json:"origin"`
	AttestationRequirement string            `json:"attestation_requirement"`
	UserVerification       string            `json:"user_verification"`
	SupportedAlgorithms    []string          `json:"supported_algorithms"`
	TimeoutSeconds         int               `json:"timeout_seconds"`
	PerPlatformConfig      map[string]string `json:"per_platform_config"`
}

func (h *Handler) handleWebAuthnConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := WebAuthnConfig{
			RPID:                   "ggid.example.com",
			RPName:                 "GGID IAM",
			Origin:                 "https://ggid.example.com",
			AttestationRequirement: "preferred",
			UserVerification:       "preferred",
			SupportedAlgorithms:    []string{"ES256", "RS256", "EdDSA"},
			TimeoutSeconds:         60,
			PerPlatformConfig: map[string]string{
				"macos":   "touch_id_preferred",
				"ios":     "face_id_preferred",
				"windows": "hello_preferred",
				"android": "fingerprint_preferred",
				"linux":   "security_key_required",
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		var req WebAuthnConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#719) field bounds + enums.
		switch req.AttestationRequirement {
		case "", "none", "preferred", "required":
		default:
			writeError(w, http.StatusBadRequest, "attestation_requirement must be none|preferred|required")
			return
		}
		if len(req.RPID) > 255 || len(req.RPName) > 255 || len(req.Origin) > 512 || len(req.UserVerification) > 32 {
			writeError(w, http.StatusBadRequest, "relying-party fields out of bounds")
			return
		}
		if req.TimeoutSeconds < 1 || req.TimeoutSeconds > 600 {
			writeError(w, http.StatusBadRequest, "timeout_seconds must be within 1..600")
			return
		}
		if len(req.SupportedAlgorithms) > 16 {
			writeError(w, http.StatusBadRequest, "supported_algorithms exceeds 16 entries")
			return
		}
		for _, a := range req.SupportedAlgorithms {
			if len(a) > 16 {
				writeError(w, http.StatusBadRequest, "supported_algorithms entry exceeds 16 chars")
				return
			}
		}
		if len(req.PerPlatformConfig) > 16 {
			writeError(w, http.StatusBadRequest, "per_platform_config exceeds 16 entries")
			return
		}
		for k, v := range req.PerPlatformConfig {
			if len(k) > 64 || len(v) > 64 {
				writeError(w, http.StatusBadRequest, "per_platform_config entry out of bounds")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
