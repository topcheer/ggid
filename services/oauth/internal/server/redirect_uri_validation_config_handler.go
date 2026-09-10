package server

import (
	"net/http"
)

type RedirectURIValidationConfig struct {
	HTTPSOnly             bool                `json:"https_only"`
	ExactMatchOnly        bool                `json:"exact_match_only"`
	LocalhostAllowlist    []string            `json:"localhost_allowlist"`
	CustomSchemeAllowlist []string            `json:"custom_scheme_allowlist"`
	PerClientPatterns     map[string][]string `json:"per_client_allowed_patterns"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleRedirectURIValidationConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"redirect URI validation configuration is not implemented; this endpoint previously returned fabricated demo data")
}
