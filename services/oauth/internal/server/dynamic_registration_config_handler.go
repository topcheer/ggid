package server

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/google/uuid"
)

type DynamicRegistrationConfig struct {
	AllowOpenRegistration    bool     `json:"allow_open_registration"`
	DefaultGrantTypes        []string `json:"default_grant_types"`
	DefaultScopes            []string `json:"default_scopes"`
	RequireSoftwareStatement bool     `json:"require_software_statement"`
	ClientURIValidation      bool     `json:"client_uri_validation"`
	AllowedTenantIDs         []string `json:"allowed_tenant_ids"`
	LogoURIValidation        bool     `json:"logo_uri_validation"`
	MaxRedirectURIs          int      `json:"max_redirect_uris"`
	AutoApprove              bool     `json:"auto_approve"`
}

// dcrConfigMu guards the global config: PUT writes it while unauthenticated
// /oauth/register requests read it (#310 R127).
var dcrConfigMu sync.RWMutex

var globalDynamicRegistrationConfig = &DynamicRegistrationConfig{
	AllowOpenRegistration: false,
	// (#1008 R81) empty by default; when AllowOpenRegistration is enabled
	// the PUT handler REQUIRES a non-empty allowlist, so open registration
	// without explicit per-tenant consent is unrepresentable.
	AllowedTenantIDs:         nil,
	DefaultGrantTypes:        []string{"authorization_code", "refresh_token"},
	DefaultScopes:            []string{"openid", "profile"},
	RequireSoftwareStatement: false,
	ClientURIValidation:      true,
	LogoURIValidation:        true,
	MaxRedirectURIs:          5,
	AutoApprove:              false,
}

// dcrTenantAllowed reports whether the given tenant may receive dynamic
// registrations under the current config (#1008 R81). Called AFTER the
// AllowOpenRegistration gate: an empty allowlist is unrepresentable via PUT
// when open registration is on, but stay fail-closed anyway.
func dcrTenantAllowed(cfg DynamicRegistrationConfig, tenantID uuid.UUID) bool {
	// (#1010 R82) nil never matches - not even if a stale/hand-swapped
	// config lists the zero UUID (defense-in-depth behind the PUT gate).
	if tenantID == uuid.Nil {
		return false
	}
	for _, id := range cfg.AllowedTenantIDs {
		if id == tenantID.String() {
			return true
		}
	}
	return false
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
		// (#1008 R81) open registration without a per-tenant allowlist let
		// ANY unauthenticated caller pick ANY existing tenant via ?tenant_id=
		// (the gateway strips X-Tenant-ID on public paths, so the query param
		// was the only - and fully client-chosen - tenant source) and mint an
		// Enabled:true confidential client with a plaintext secret. The allow
		// list is now mandatory whenever open registration is on (the config
		// is in-memory only, so there is no stored state to migrate).
		if cfg.AllowOpenRegistration {
			if len(cfg.AllowedTenantIDs) == 0 {
				writeJSONError(w, r, http.StatusBadRequest, "allowed_tenant_ids must list at least one tenant when allow_open_registration is enabled")
				return
			}
			if len(cfg.AllowedTenantIDs) > 256 {
				writeJSONError(w, r, http.StatusBadRequest, "allowed_tenant_ids exceeds the maximum of 256 entries")
				return
			}
			// (#1010 R82) uuid.Parse accepts the nil UUID and braced/URN/upper
			// forms: a zero UUID on the list would match tcTenantID()==uuid.Nil
			// and land unauthenticated clients in a NULL tenant no admin view
			// lists (oauth_clients has no tenants FK); non-canonical spellings
			// parse but never match the dcrTenantAllowed string compare (dead
			// entries the admin believes are allowlisting). Reject the zero UUID
			// (the samlACSTenant canon) and store the canonical lowercase form.
			for i, id := range cfg.AllowedTenantIDs {
				parsed, perr := uuid.Parse(id)
				if perr != nil {
					writeJSONError(w, r, http.StatusBadRequest, "allowed_tenant_ids entries must be UUIDs")
					return
				}
				if parsed == uuid.Nil {
					writeJSONError(w, r, http.StatusBadRequest, "allowed_tenant_ids entries must be non-nil UUIDs")
					return
				}
				cfg.AllowedTenantIDs[i] = parsed.String()
			}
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
