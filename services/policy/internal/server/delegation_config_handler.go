package httpserver

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
)

type DelegationConfig struct {
	MaxDelegationDepth              int      `json:"max_delegation_depth"`
	AllowedDelegatorRoles           []string `json:"allowed_delegator_roles"`
	DelegationExpiryHours           int      `json:"delegation_expiry_hours"`
	RevocationByDelegator           bool     `json:"revocation_by_delegator"`
	RequireConsent                  bool     `json:"require_consent"`
	AuditAllDelegations             bool     `json:"audit_all_delegations"`
	CascadeRevokeOnDelegatorDisable bool     `json:"cascade_revoke_on_delegator_disable"`
}

var globalDelegationConfig = &DelegationConfig{
	MaxDelegationDepth:              3,
	AllowedDelegatorRoles:           []string{"admin", "manager", "security_admin"},
	DelegationExpiryHours:           24,
	RevocationByDelegator:           true,
	RequireConsent:                  true,
	AuditAllDelegations:             true,
	CascadeRevokeOnDelegatorDisable: true,
}

// (#624 R43) unsynchronized pointer swap vs concurrent GET read - same
// family as #561/#607/#153; atomic.Pointer per repo canon.
var delegationConfigP atomic.Pointer[DelegationConfig]

func init() { delegationConfigP.Store(globalDelegationConfig) }

func (s *HTTPServer) handleDelegationConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY: PUT modifies a global singleton config affecting all tenants.
	// Require platform:admin scope, same as handleDefaultAction.
	if r.Method == http.MethodPut && !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required to modify delegation config")
		return
	}
	// SECURITY: require valid tenant context.
	if callerTenant(r) == "" {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(delegationConfigP.Load()) // (#624 R43)
	case http.MethodPut:
		var cfg DelegationConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#628 R44) floor-only validation: depth had no ceiling and
		// DelegationExpiryHours had NO check at all (0/negative/1e9 hours
		// persisted). Family canon: #607 ttl bounds, #626 1..3650 days.
		if cfg.MaxDelegationDepth < 1 || cfg.MaxDelegationDepth > 32 {
			writeJSONError(w, http.StatusBadRequest, "max_delegation_depth must be between 1 and 32")
			return
		}
		if cfg.DelegationExpiryHours < 1 || cfg.DelegationExpiryHours > 24*3650 {
			writeJSONError(w, http.StatusBadRequest, "delegation_expiry_hours must be between 1 and 87600")
			return
		}
		delegationConfigP.Store(&cfg) // (#624 R43)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
