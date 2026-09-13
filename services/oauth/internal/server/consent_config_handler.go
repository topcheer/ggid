package server

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
)

type ConsentConfig struct {
	ConsentTemplatePerScope    map[string]string `json:"consent_template_per_scope"`
	ConsentExpiryDays          int               `json:"consent_expiry_days"`
	AllowRememberConsent       bool              `json:"allow_remember_consent"`
	RequireExplicitForScopes   []string          `json:"require_explicit_for_scopes"`
	PerClientConsentOverride   bool              `json:"per_client_consent_override"`
	DynamicConsentRegistration bool              `json:"dynamic_consent_registration"`
	ConsentRevocationEndpoint  string            `json:"consent_revocation_endpoint"`
}

var globalConsentConfig = &ConsentConfig{
	ConsentTemplatePerScope: map[string]string{
		"openid":         "We need to verify your identity.",
		"profile":        "Access your basic profile information.",
		"email":          "Access your email address.",
		"offline_access": "Access your data even when you are offline.",
	},
	ConsentExpiryDays:          90,
	AllowRememberConsent:       true,
	RequireExplicitForScopes:   []string{"offline_access", "admin"},
	PerClientConsentOverride:   true,
	DynamicConsentRegistration: false,
	ConsentRevocationEndpoint:  "/api/v1/oauth/consent/revoke",
}

// (#624 R43) twin of the #607/#561/#153 config handlers: the global
// pointer swap was unsynchronized while GET read it concurrently.
var consentConfig atomic.Pointer[ConsentConfig]

func init() { consentConfig.Store(globalConsentConfig) }

func handleConsentConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(consentConfig.Load())
	case http.MethodPut:
		// (#624 R43) sibling config mutations (delegation isAdminRequest,
		// client_lifecycle admin gate) are gated; this PUT was not.
		if !hasAdminScopeHeader(r) {
			writeJSONError(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		var cfg ConsentConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.ConsentExpiryDays < 1 {
			writeJSONError(w, r, http.StatusBadRequest, "consent_expiry_days must be at least 1")
			return
		}
		consentConfig.Store(&cfg) // (#624 R43)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
