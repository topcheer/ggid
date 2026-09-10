package server

import (
	"net/http"
)

type TokenRotationClientConfig struct {
	ClientID             string `json:"client_id"`
	RotationIntervalDays int    `json:"rotation_interval_days"`
	MaxAgeDays           int    `json:"max_age_days"`
	NotifyBeforeDays     int    `json:"notify_before_days"`
	AutoRotate           bool   `json:"auto_rotate"`
	GracePeriodHours     int    `json:"grace_period_hours"`
}

type TokenRotationConfig struct {
	PerClient      []TokenRotationClientConfig `json:"per_client"`
	GlobalDefaults struct {
		DefaultRotationDays int  `json:"default_rotation_days"`
		DefaultMaxAgeDays   int  `json:"default_max_age_days"`
		DefaultNotifyBefore int  `json:"default_notify_before_days"`
		DefaultAutoRotate   bool `json:"default_auto_rotate"`
	} `json:"global_defaults"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleTokenRotationConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"token rotation configuration is not implemented; this endpoint previously returned fabricated demo data")
}
