package server

import (
	"net/http"
)

type JARConfig struct {
	RequireJAR         bool              `json:"require_jar"`
	JARLifetimeSeconds int               `json:"jar_lifetime_seconds"`
	SigningAlg         string            `json:"signing_alg"`
	PerClientOverride  map[string]string `json:"per_client_override"`
	EncryptionOptional bool              `json:"encryption_optional"`
	UsageStats         struct {
		TotalRequests int     `json:"total_requests"`
		JARRequests   int     `json:"jar_requests"`
		AdoptionRate  float64 `json:"adoption_rate"`
	} `json:"usage_stats"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleJARConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"JAR (JWT Secured Authorization Request) configuration is not implemented; this endpoint previously returned fabricated demo data")
}
