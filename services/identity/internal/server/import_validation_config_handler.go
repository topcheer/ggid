package server

import (
	"encoding/json"
	"net/http"
	"sync"
)

type ImportValidationConfig struct {
	AllowedFormats       []string          `json:"allowed_formats"`
	MaxBatchSize         int               `json:"max_batch_size"`
	DryRunDefault        bool              `json:"dry_run_default"`
	FieldMappingTemplate map[string]string `json:"field_mapping_template"`
	RequiredFields       []string          `json:"required_fields"`
	ConflictResolution   string            `json:"conflict_resolution"`
	ValidationRules      []string          `json:"validation_rules"`
	PreImportHook        string            `json:"pre_import_hook"`
}

// importValidationConfigMu guards the global pointer swap (#445 R234 sa-94:
// unsynchronized pointer write vs unlocked GET read was a data race; mirror
// of the ldapConfigStore RWMutex pattern).
var (
	importValidationConfigMu     sync.RWMutex
	globalImportValidationConfig = &ImportValidationConfig{
		AllowedFormats:       []string{"csv", "json", "scim"},
		MaxBatchSize:         10000,
		DryRunDefault:        true,
		FieldMappingTemplate: map[string]string{"username": "userName", "email": "emails[0].value", "first_name": "name.givenName", "last_name": "name.familyName"},
		RequiredFields:       []string{"username", "email"},
		ConflictResolution:   "skip",
		ValidationRules:      []string{"email_format", "phone_format", "unique_check"},
		PreImportHook:        "",
	}
)

func (h *HTTPHandler) handleImportValidationConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// (#437 R226) global config was readable by any relay-authenticated
		// user - gate reads at admin (mirrors #434 account-linking).
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		importValidationConfigMu.RLock()
		cfg := globalImportValidationConfig
		importValidationConfigMu.RUnlock()
		json.NewEncoder(w).Encode(cfg)
	case http.MethodPut:
		// (#R193 ledger V3 sa-148/sa-150 P2-latent -> closed #437 R226)
		// process-global with no tenant binding - platform:admin only
		// (#434 rule: globals affect ALL tenants), not the weaker
		// sbHasAdminScope that admits tenant:admin.
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "platform admin scope required")
			return
		}
		var cfg ImportValidationConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.MaxBatchSize < 1 {
			writeJSONError(w, http.StatusBadRequest, "max_batch_size must be at least 1")
			return
		}
		importValidationConfigMu.Lock()
		globalImportValidationConfig = &cfg
		importValidationConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
