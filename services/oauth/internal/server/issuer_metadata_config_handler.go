package server

import (
	"net/http"
)

type IssuerMetadataConfig struct {
	IssuerURL                     string   `json:"issuer_url"`
	SupportedResponseTypes        []string `json:"supported_response_types"`
	SupportedSubjectTypes         []string `json:"supported_subject_types"`
	ClaimTypesSupported           []string `json:"claim_types_supported"`
	RequestParameterSupported     bool     `json:"request_parameter_supported"`
	RequireRequestURIRegistration bool     `json:"require_request_uri_registration"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleIssuerMetadataConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"issuer metadata configuration is not implemented; this endpoint previously returned fabricated demo data")
}
