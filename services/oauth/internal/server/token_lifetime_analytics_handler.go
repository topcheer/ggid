package server

import (
	"net/http"
)

// tokenLifetimeRecord tracks token lifetime metrics per client.
type tokenLifetimeRecord struct {
	ClientID       string  `json:"client_id"`
	ClientName     string  `json:"client_name"`
	TokenType      string  `json:"token_type"`
	AvgLifetime    float64 `json:"avg_lifetime_seconds"`
	MedianLifetime float64 `json:"median_lifetime_seconds"`
	MinLifetime    float64 `json:"min_lifetime_seconds"`
	MaxLifetime    float64 `json:"max_lifetime_seconds"`
	ShortLivedPct  float64 `json:"short_lived_pct"` // % of tokens < 1h
	LongLivedPct   float64 `json:"long_lived_pct"`  // % of tokens > 24h
	TotalTokens    int     `json:"total_tokens"`
	ActiveTokens   int     `json:"active_tokens"`
}

// GET /api/v1/oauth/token-lifetime/analytics?group_by=client
// Returns token lifetime statistics broken down by client.
// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleTokenLifetimeAnalytics(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"token lifetime analytics is not implemented; this endpoint previously returned fabricated demo data")
}
