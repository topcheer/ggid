package server

import (
	"net/http"
)

type CIBAConfig struct {
	Enabled            bool              `json:"enabled"`
	BindingMessage     string            `json:"binding_message"`
	MaxPollingInterval int               `json:"max_polling_interval_seconds"`
	RequestedExpiryMax int               `json:"requested_expiry_max_seconds"`
	TokenDeliveryMode  string            `json:"token_delivery_mode"`
	PerClientConfig    map[string]string `json:"per_client_config"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleCIBAConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"CIBA configuration is not implemented; this endpoint previously returned fabricated demo data")
}
