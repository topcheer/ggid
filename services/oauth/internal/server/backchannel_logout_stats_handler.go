package server

import (
	"net/http"
)

type FailureReason struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type IDPProviderStat struct {
	Provider     string  `json:"provider"`
	Requests     int     `json:"requests"`
	SuccessPct   float64 `json:"success_pct"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
}

type BackchannelLogoutStats struct {
	TotalLogoutRequests int               `json:"total_logout_requests"`
	SuccessfulLogoutPct float64           `json:"successful_logout_pct"`
	FailedLogoutCount   int               `json:"failed_logout_count"`
	TopFailureReasons   []FailureReason   `json:"top_failure_reasons"`
	AvgLatencyMs        float64           `json:"avg_latency_ms"`
	ByIDPProvider       []IDPProviderStat `json:"by_idp_provider"`
	GeneratedAt         string            `json:"generated_at"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleBackchannelLogoutStats(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"backchannel logout statistics is not implemented; this endpoint previously returned fabricated demo data")
}
