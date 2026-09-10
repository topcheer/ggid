package server

import (
	"net/http"
)

type DPoPConfig struct {
	RequireDPoP         bool            `json:"require_dpop"`
	PerClientOverride   map[string]bool `json:"per_client_override"`
	ProofMaxAgeSeconds  int             `json:"proof_max_age_seconds"`
	KeyBindingAlgorithm string          `json:"key_binding_algorithm"`
	DPoPStats           struct {
		TotalProofs    int     `json:"total_proofs"`
		ValidProofs    int     `json:"valid_proofs"`
		ReplayDetected int     `json:"replay_detected"`
		ValidationRate float64 `json:"validation_rate"`
	} `json:"dpop_stats"`
	ExemptedClients []string `json:"exempted_clients"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleDPoPConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"DPoP configuration is not implemented; this endpoint previously returned fabricated demo data")
}
