package server

import (
	"net/http"
)

type ClientConsentSummary struct {
	ClientName      string   `json:"client_name"`
	UserCount       int      `json:"user_count"`
	Scopes          []string `json:"scopes"`
	LastGranted     string   `json:"last_granted"`
	RevocationTrend float64  `json:"revocation_trend_30d"`
	PendingExpiry   int      `json:"pending_expiry"`
}

type ConsentDashboardResult struct {
	ActiveConsents   []ClientConsentSummary `json:"active_consents"`
	TotalActiveUsers int                    `json:"total_active_users"`
	TotalRevocations int                    `json:"total_revocations_30d"`
	ExpiringSoon     int                    `json:"expiring_within_7d"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleConsentDashboard(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"consent dashboard is not implemented; this endpoint previously returned fabricated demo data")
}
