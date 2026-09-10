package server

import (
	"net/http"
)

type AbandonmentStep struct {
	Step  string  `json:"step"`
	Count int     `json:"count"`
	Pct   float64 `json:"pct"`
}

type AuthorizeClientStat struct {
	ClientID      string  `json:"client_id"`
	ClientName    string  `json:"client_name"`
	Attempts      int     `json:"attempts"`
	ConsentRate   float64 `json:"consent_rate"`
	AvgDurationMs float64 `json:"avg_duration_ms"`
}

type AuthorizeFlowStats struct {
	TotalAttempts     int                   `json:"total_attempts"`
	ConsentRate       float64               `json:"consent_rate"`
	AbandonmentAtStep []AbandonmentStep     `json:"abandonment_at_step"`
	AvgDurationMs     float64               `json:"avg_duration_ms"`
	TopClients        []AuthorizeClientStat `json:"top_clients"`
	RedirectURIErrors int                   `json:"redirect_uri_errors"`
	PKCEAdoptionPct   float64               `json:"pkce_adoption_pct"`
	GeneratedAt       string                `json:"generated_at"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleAuthorizeFlowStats(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"authorize flow statistics is not implemented; this endpoint previously returned fabricated demo data")
}
