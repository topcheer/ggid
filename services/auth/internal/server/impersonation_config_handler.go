package server

import (
	"sync"

	"encoding/json"
	"net/http"
)

type ImpersonationConfig struct {
	AllowedImpersonators []string `json:"allowed_impersonators"`
	RequireReason        bool     `json:"require_reason"`
	MaxDurationMinutes   int      `json:"max_duration_minutes"`
	AuditLevel           string   `json:"audit_level"`
	RequireTargetConsent bool     `json:"require_target_consent"`
	AutoRevokeOnIdle     bool     `json:"auto_revoke_on_idle"`
	RestrictToRoles      []string `json:"restrict_to_roles"`
}

var globalImpersonationConfig = &ImpersonationConfig{
	AllowedImpersonators: []string{"admin", "support_admin", "security_admin"},
	RequireReason:        true,
	MaxDurationMinutes:   30,
	AuditLevel:           "full",
	RequireTargetConsent: true,
	AutoRevokeOnIdle:     true,
	RestrictToRoles:      []string{"user", "manager"},
}

var impersonationConfigMu sync.RWMutex

func (h *Handler) handleImpersonationConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY: PUT modifies global config — require platform:admin scope.
	if r.Method == http.MethodPut {
		scopes := r.Header.Get("X-Scopes")
		// SECURITY: Exact scope matching — strings.Contains allows substring bypass.
		// (#463 R260) canonical EqualFold matcher (comma-only: gateway emits commas).
		if !hasAuthScope(scopes, "platform:admin") {
			writeError(w, http.StatusForbidden, "platform:admin scope required")
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		impersonationConfigMu.RLock()
		cfg := globalImpersonationConfig
		impersonationConfigMu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(cfg)
	case http.MethodPut:
		var cfg ImpersonationConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.MaxDurationMinutes < 1 || cfg.MaxDurationMinutes > 480 {
			// (#782 F3 R32) lower bound only before: 10^12-minute impersonation
			// sessions were accepted. 8h aligns with the #87 R39 24h consent
			// family tightened.
			writeError(w, http.StatusBadRequest, "max_duration_minutes must be within [1,480]")
			return
		}
		// (#782 F3 R32) AuditLevel any-string -> enum; role arrays capped.
		switch cfg.AuditLevel {
		case "", "none", "summary", "full":
		default:
			writeError(w, http.StatusBadRequest, "audit_level must be one of none|summary|full")
			return
		}
		for _, list := range []struct {
			name string
			vals []string
		}{{"allowed_impersonators", cfg.AllowedImpersonators}, {"restrict_to_roles", cfg.RestrictToRoles}} {
			if len(list.vals) > 64 {
				writeError(w, http.StatusBadRequest, list.name+" too many entries (max 64)")
				return
			}
			for _, v := range list.vals {
				if len(v) > 256 {
					writeError(w, http.StatusBadRequest, list.name+" entry too long (max 256)")
					return
				}
			}
		}
		impersonationConfigMu.Lock()
		globalImpersonationConfig = &cfg
		impersonationConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
