package server

import (
	"net/http"
)

// rotationPolicy holds token auto-rotation config per client.
type rotationPolicy struct {
	ClientID          string `json:"client_id"`
	IntervalDays      int    `json:"interval_days"`
	MaxAgeHours       int    `json:"max_age_hours"`
	NotifyBeforeHours int    `json:"notify_before_hours"`
	AutoRotate        bool   `json:"auto_rotate"`
}

// GET/PUT /api/v1/oauth/clients/{id}/rotation-policy
// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleRotationPolicy(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"rotation policy is not implemented; this endpoint previously returned fabricated demo data")
}
