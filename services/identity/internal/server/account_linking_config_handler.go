package server

import (
	"encoding/json"
	"net/http"
	"sync"
)

type AccountLinkingConfig struct {
	AllowedProviders        []string                `json:"allowed_providers"`
	AutoLinkOnEmailMatch    bool                    `json:"auto_link_on_email_match"`
	RequireVerificationLink bool                    `json:"require_verification_for_link"`
	MaxLinkedAccounts       int                     `json:"max_linked_accounts"`
	UnlinkCooldownHours     int                     `json:"unlink_cooldown_hours"`
	PerProviderConfig       map[string]ProviderLink `json:"per_provider_config"`
}

type ProviderLink struct {
	DisplayName      string `json:"display_name"`
	Enabled          bool   `json:"enabled"`
	LinkOnMatch      bool   `json:"link_on_match"`
	VerifyBeforeLink bool   `json:"verify_before_link"`
}

// accountLinkingConfigMu guards the global pointer swap (#445 R234 sa-94).
var (
	accountLinkingConfigMu     sync.RWMutex
	globalAccountLinkingConfig = &AccountLinkingConfig{
		AllowedProviders:        []string{"google", "github", "microsoft", "saml", "oidc"},
		AutoLinkOnEmailMatch:    false,
		RequireVerificationLink: true,
		MaxLinkedAccounts:       5,
		UnlinkCooldownHours:     24,
		PerProviderConfig: map[string]ProviderLink{
			"google":    {DisplayName: "Google", Enabled: true, LinkOnMatch: true, VerifyBeforeLink: true},
			"github":    {DisplayName: "GitHub", Enabled: true, LinkOnMatch: false, VerifyBeforeLink: true},
			"microsoft": {DisplayName: "Microsoft", Enabled: true, LinkOnMatch: true, VerifyBeforeLink: true},
			"saml":      {DisplayName: "SAML IdP", Enabled: false, LinkOnMatch: false, VerifyBeforeLink: true},
			"oidc":      {DisplayName: "OIDC Provider", Enabled: true, LinkOnMatch: true, VerifyBeforeLink: true},
		},
	}
)

func (h *HTTPHandler) handleAccountLinkingConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// (#434 R224) the global security config was readable by ANY
		// relay-authenticated user - gate reads at admin too.
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		accountLinkingConfigMu.RLock()
		cfg := globalAccountLinkingConfig
		accountLinkingConfigMu.RUnlock()
		json.NewEncoder(w).Encode(cfg)
	case http.MethodPut:
		// (#R193 ledger V3, sa-148/sa-150 P2-latent) process-global config
		// write with no gate: AutoLinkOnEmailMatch+VerifyBeforeLink=false is
		// a classic pre-account-takeover pair; gated now (sdjwt family
		// pattern) so the day a linking engine consumes this global it is
		// already admin-only.
		// (#434 R224) this writes a PROCESS-GLOBAL singleton with no tenant
		// binding - sbHasAdminScope admits tenant:admin, but policy's
		// isAdminRequest deliberately requires platform:admin for globals
		// ("global singletons affect ALL tenants"). Mirror that strength.
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "platform admin scope required")
			return
		}
		var cfg AccountLinkingConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.MaxLinkedAccounts < 1 {
			writeJSONError(w, http.StatusBadRequest, "max_linked_accounts must be at least 1")
			return
		}
		accountLinkingConfigMu.Lock()
		globalAccountLinkingConfig = &cfg
		accountLinkingConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
