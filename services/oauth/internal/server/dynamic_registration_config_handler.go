package server

import (
	"encoding/json"
	"net/http"
	"sync"
)

type DynamicRegistrationConfig struct {
	AllowOpenRegistration    bool     `json:"allow_open_registration"`
	DefaultGrantTypes        []string `json:"default_grant_types"`
	DefaultScopes            []string `json:"default_scopes"`
	RequireSoftwareStatement bool     `json:"require_software_statement"`
	ClientURIValidation      bool     `json:"client_uri_validation"`
	LogoURIValidation        bool     `json:"logo_uri_validation"`
	MaxRedirectURIs          int      `json:"max_redirect_uris"`
	AutoApprove              bool     `json:"auto_approve"`
}

// dcrConfigMu guards the global config: PUT writes it while unauthenticated
// /oauth/register requests read it (#310 R127).
var dcrConfigMu sync.RWMutex

var globalDynamicRegistrationConfig = &DynamicRegistrationConfig{
	AllowOpenRegistration:    false,
	DefaultGrantTypes:        []string{"authorization_code", "refresh_token"},
	DefaultScopes:            []string{"openid", "profile"},
	RequireSoftwareStatement: false,
	ClientURIValidation:      true,
	LogoURIValidation:        true,
	MaxRedirectURIs:          5,
	AutoApprove:              false,
}

// getDynamicRegistrationConfig returns a snapshot of the DCR config under
// read lock (#310 R127 - the knobs are now enforced at registration).
func getDynamicRegistrationConfig() DynamicRegistrationConfig {
	dcrConfigMu.RLock()
	defer dcrConfigMu.RUnlock()
	return *globalDynamicRegistrationConfig
}

func handleDynamicRegistrationConfig(w http.ResponseWriter, r *http.Request) {
	// (#53 batch 4, R145) admin gate: platform-level policy surface.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		cfg := getDynamicRegistrationConfig() // (#310 R127 sa-231) RLock snapshot - GET raced the PUT pointer swap
		json.NewEncoder(w).Encode(&cfg)
	case http.MethodPut:
		var cfg DynamicRegistrationConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.MaxRedirectURIs < 1 {
			writeJSONError(w, r, http.StatusBadRequest, "max_redirect_uris must be at least 1")
			return
		}
		dcrConfigMu.Lock()
		globalDynamicRegistrationConfig = &cfg
		dcrConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
