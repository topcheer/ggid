package server

import (
	"net/http"
)

type PARConfig struct {
	RequirePAR         bool            `json:"require_par"`
	PARLifetimeSeconds int             `json:"par_lifetime_seconds"`
	MaxRequestSizeKB   int             `json:"max_request_size_kb"`
	PerClientOverride  map[string]bool `json:"per_client_override"`
	ExemptedClients    []string        `json:"exempted_clients"`
	PARUsageStats      struct {
		TotalAuthzReqs int     `json:"total_authz_requests"`
		PARRequests    int     `json:"par_requests"`
		AdoptionRate   float64 `json:"adoption_rate"`
	} `json:"par_usage_stats"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handlePARConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"PAR (Pushed Authorization Requests) configuration is not implemented; this endpoint previously returned fabricated demo data")
}
