package server

import (
	"net/http"
)

type TokenRevocationStatsResult struct {
	TotalRevocations int            `json:"total_revocations"`
	ByReason         map[string]int `json:"by_reason"`
	ByClient         []struct {
		ClientID  string `json:"client_id"`
		Count     int    `json:"count"`
		TopReason string `json:"top_reason"`
	} `json:"by_client"`
	Trend30d []int `json:"trend_30d"`
	PeakHour int   `json:"peak_hour"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleTokenRevocationStats(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"token revocation statistics is not implemented; this endpoint previously returned fabricated demo data")
}
