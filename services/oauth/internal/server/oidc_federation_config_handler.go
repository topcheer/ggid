package server

import (
	"net/http"
)

type OIDCFederationConfig struct {
	TrustAnchors               []string `json:"trust_anchors"`
	FederatedProviders         []string `json:"federated_providers"`
	AutoDiscovery              bool     `json:"auto_discovery"`
	TrustResolutionPolicy      string   `json:"trust_resolution_policy"`
	EntityCategoryRequirements []string `json:"entity_category_requirements"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleOIDCFederationConfig(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"OIDC federation configuration is not implemented; this endpoint previously returned fabricated demo data")
}
