package server

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
)

type ClientLifecycleConfig struct {
	AllowedGrantTypesPerEnv      map[string][]string `json:"allowed_grant_types_per_environment"`
	DefaultTokenTTL              int                 `json:"default_token_ttl_seconds"`
	RefreshTokenRotation         string              `json:"refresh_token_rotation"`
	ConsentRequiredScopes        []string            `json:"consent_required_scopes"`
	ClientSecretRotationDays     int                 `json:"client_secret_rotation_days"`
	InactiveClientDeactivateDays int                 `json:"inactive_client_deactivate_days"`
}

var globalClientLifecycleConfig = &ClientLifecycleConfig{
	AllowedGrantTypesPerEnv: map[string][]string{
		"production":  {"authorization_code", "refresh_token", "client_credentials"},
		"staging":     {"authorization_code", "refresh_token", "client_credentials", "device_code"},
		"development": {"authorization_code", "refresh_token", "client_credentials", "password", "device_code"},
	},
	DefaultTokenTTL:              3600,
	RefreshTokenRotation:         "rotating",
	ConsentRequiredScopes:        []string{"openid", "profile", "email"},
	ClientSecretRotationDays:     90,
	InactiveClientDeactivateDays: 180,
}

// (#607 R36) twin of the audit (#153 RWMutex) and policy (#561
// atomic.Pointer) config handlers: the global pointer swap was
// unsynchronized while GET read it concurrently, and validation was
// floor-only.
var clientLifecycleConfigMu atomic.Pointer[ClientLifecycleConfig]

func init() { clientLifecycleConfigMu.Store(globalClientLifecycleConfig) }

func handleClientLifecycleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(clientLifecycleConfigMu.Load())
	case http.MethodPut:
		// (#662 R55) same family gate as consent_config (:48): an ungated
		// PUT could rewrite global lifecycle policy - enable password grant
		// in prod, stretch token TTL, disable secret rotation.
		if !hasAdminScopeHeader(r) {
			writeJSONError(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		var cfg ClientLifecycleConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.DefaultTokenTTL < 60 || cfg.DefaultTokenTTL > 86400 {
			writeJSONError(w, r, http.StatusBadRequest, "default_token_ttl_seconds must be within [60, 86400]")
			return
		}
		switch cfg.RefreshTokenRotation {
		case "", "rotate", "reuse":
		default:
			writeJSONError(w, r, http.StatusBadRequest, "refresh_token_rotation must be rotate|reuse")
			return
		}
		if cfg.ClientSecretRotationDays < 0 || cfg.ClientSecretRotationDays > 3650 {
			writeJSONError(w, r, http.StatusBadRequest, "client_secret_rotation_days must be within [0, 3650]")
			return
		}
		if cfg.InactiveClientDeactivateDays < 0 || cfg.InactiveClientDeactivateDays > 3650 {
			writeJSONError(w, r, http.StatusBadRequest, "inactive_client_deactivate_days must be within [0, 3650]")
			return
		}
		clientLifecycleConfigMu.Store(&cfg)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
