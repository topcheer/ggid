package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
)

// getMFAConfigForTenant returns the MFA config for a given tenant.
// Currently uses global config (all tenants share). Future: per-tenant override.
func getMFAConfigForTenant(tenantID string) *MFAConfig {
	// (#450 R237 sa-103) RLock snapshot + copy: the PUT arm swaps the
	// package-level pointer; returning the raw pointer raced the encode.
	mfaConfigMu.RLock()
	cp := *globalMFAConfig
	mfaConfigMu.RUnlock()
	return &cp
}

type MFAConfig struct {
	EnforcedRoles    []string         `json:"enforced_roles"`
	EnforcedForAll   bool             `json:"enforced_for_all"`
	AllowedFactors   []string         `json:"allowed_factors"`
	TOTPSettings     TOTPSettings     `json:"totp_settings"`
	WebAuthnSettings WebAuthnSettings `json:"webauthn_settings"`
	PushSettings     PushSettings     `json:"push_settings"`
	BackupCodes      BackupCodeConfig `json:"backup_codes"`
}

type TOTPSettings struct {
	Issuer string `json:"issuer"`
	Digits int    `json:"digits"`
	Period int    `json:"period"`
}

type WebAuthnSettings struct {
	RPID    string `json:"rp_id"`
	Origin  string `json:"origin"`
	Timeout int    `json:"timeout_ms"`
}

type PushSettings struct {
	Provider string `json:"provider"`
	APIKey   string `json:"api_key"`
}

type BackupCodeConfig struct {
	Enabled              bool `json:"enabled"`
	Count                int  `json:"count"`
	RegenerationCooldown int  `json:"regeneration_cooldown_hours"`
}

// mfaConfigMu guards the global pointer swap (#450 R237 sa-103 - the one
// #445-family straggler; sibling pattern is hash_chain_config_handler.go).
var (
	mfaConfigMu     sync.RWMutex
	globalMFAConfig = &MFAConfig{
		EnforcedRoles:  []string{"admin", "security_admin", "compliance_officer"},
		EnforcedForAll: false,
		AllowedFactors: []string{"totp", "webauthn", "push", "sms"},
		TOTPSettings: TOTPSettings{
			Issuer: "GGID",
			Digits: 6,
			Period: 30,
		},
		WebAuthnSettings: WebAuthnSettings{
			RPID:    os.Getenv("WEBAUTHN_RP_ID"),
			Origin:  "https://auth.ggid.example",
			Timeout: 60000,
		},
		PushSettings: PushSettings{
			Provider: "fcm",
			APIKey:   "",
		},
		BackupCodes: BackupCodeConfig{
			Enabled:              true,
			Count:                10,
			RegenerationCooldown: 24,
		},
	}
)

func (h *Handler) handleMFAConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// SECURITY: Return per-tenant config using tenant_id from context/header
		tenantKey := r.Header.Get("X-Tenant-ID")
		if tenantKey == "" {
			writeError(w, http.StatusForbidden, "tenant context required")
			return
		}
		cfg := getMFAConfigForTenant(tenantKey)
		// (#782 F2 R32) Strip secrets before echoing: the GET arm checks no
		// scope and the gateway admin table does not cover this route, so any
		// JWT user could read PushSettings.APIKey verbatim.
		sanitized := *cfg
		sanitized.PushSettings = PushSettings{Provider: cfg.PushSettings.Provider}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(sanitized)
	case http.MethodPut:
		// SECURITY: Only platform:admin can change MFA enforcement globally.
		// Not tenant:admin — this is a global setting.
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "platform:admin scope required to modify MFA config")
			return
		}
		var cfg MFAConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#782 F2 R32) The decode used to swap the global pointer raw:
		// digits/period/count/timeout accepted negatives and huge values.
		// NOTE: TOTP/backup-code numbers are still consumed from hardcoded
		// defaults (mfa_service.go) - wiring these settings is a separate
		// product decision tracked on #782; validation lands first so the
		// stored config is at least well-formed.
		if d := cfg.TOTPSettings.Digits; d != 0 && d != 6 && d != 8 {
			writeError(w, http.StatusBadRequest, "totp digits must be 6 or 8")
			return
		}
		if p := cfg.TOTPSettings.Period; p != 0 && (p < 15 || p > 300) {
			writeError(w, http.StatusBadRequest, "totp period must be within [15,300] seconds")
			return
		}
		if i := cfg.TOTPSettings.Issuer; len(i) > 256 {
			writeError(w, http.StatusBadRequest, "totp issuer too long (max 256)")
			return
		}
		if t := cfg.WebAuthnSettings.Timeout; t != 0 && (t < 10000 || t > 600000) {
			writeError(w, http.StatusBadRequest, "webauthn timeout must be within [10000,600000] ms")
			return
		}
		if o := cfg.WebAuthnSettings.Origin; o != "" {
			if len(o) > 2048 || !strings.HasPrefix(o, "https://") {
				writeError(w, http.StatusBadRequest, "webauthn origin must be an https:// URL (max 2048)")
				return
			}
		}
		if rp := cfg.WebAuthnSettings.RPID; len(rp) > 253 {
			writeError(w, http.StatusBadRequest, "webauthn rp_id too long (max 253)")
			return
		}
		if n := cfg.BackupCodes.Count; n != 0 && (n < 1 || n > 20) {
			writeError(w, http.StatusBadRequest, "backup_codes count must be within [1,20]")
			return
		}
		if cd := cfg.BackupCodes.RegenerationCooldown; cd != 0 && (cd < 0 || cd > 24) {
			writeError(w, http.StatusBadRequest, "backup_codes regeneration_cooldown must be within [0,24] hours")
			return
		}
		validFactors := map[string]bool{"totp": true, "webauthn": true, "push": true, "sms": true}
		if len(cfg.AllowedFactors) > 16 {
			writeError(w, http.StatusBadRequest, "too many allowed_factors (max 16)")
			return
		}
		for _, f := range cfg.AllowedFactors {
			if !validFactors[f] {
				writeError(w, http.StatusBadRequest, "unsupported mfa factor: "+f)
				return
			}
		}
		if len(cfg.EnforcedRoles) > 64 {
			writeError(w, http.StatusBadRequest, "too many enforced_roles (max 64)")
			return
		}
		for _, rle := range cfg.EnforcedRoles {
			if len(rle) > 256 {
				writeError(w, http.StatusBadRequest, "enforced role too long (max 256)")
				return
			}
		}
		mfaConfigMu.Lock()
		globalMFAConfig = &cfg
		mfaConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
