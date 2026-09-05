package server

// (#53 batch 4, R145) these handlers previously served fabricated demo
// data (hardcoded stats/config for ANY caller, PUT echoing success with
// zero persistence). The old gap-regression tests below asserted those
// fabricated payloads as the contract; they now assert the honest
// contract: 403 without admin scope, 501 with it.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func stubDo(t *testing.T, h func(http.ResponseWriter, *http.Request), scopes string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/x", nil)
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	w := httptest.NewRecorder()
	h(w, req)
	return w
}

var batch4Stubs = map[string]func(http.ResponseWriter, *http.Request){
	"authorize_flow_stats":     handleAuthorizeFlowStats,
	"token_binding_stats":      handleTokenBindingStats,
	"dpop_config":              handleDPoPConfig,
	"ciba_config":              handleCIBAConfig,
	"jar_config":               handleJARConfig,
	"par_config":               handlePARConfig,
	"redirect_uri_validation":  handleRedirectURIValidationConfig,
	"oidc_federation_config":   handleOIDCFederationConfig,
	"token_rotation_config":    handleTokenRotationConfig,
	"backchannel_logout_stats": handleBackchannelLogoutStats,
	"token_revocation_stats":   handleTokenRevocationStats,
	"grant_type_stats":         handleGrantTypeStats,
	"token_lifetime_analytics": handleTokenLifetimeAnalytics,
	"analytics_summary":        handleAnalyticsSummary,
	"client_analytics":         handleClientAnalytics,
	"consent_analytics":        handleConsentAnalytics,
	"onboarding_checklist":     handleOnboardingChecklist,
	"consent_dashboard":        handleConsentDashboard,
	"rotation_policy":          handleRotationPolicy,
	"issuer_metadata_config":   handleIssuerMetadataConfig,
}

func TestBatch4Stubs_GatedAndHonest501(t *testing.T) {
	for name, h := range batch4Stubs {
		if w := stubDo(t, h, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: no-scope got %d, want 403", name, w.Code)
		}
		if w := stubDo(t, h, "openid users:read"); w.Code != http.StatusForbidden {
			t.Errorf("%s: non-admin got %d, want 403", name, w.Code)
		}
		if w := stubDo(t, h, "tenant:admin"); w.Code != http.StatusNotImplemented {
			t.Errorf("%s: admin got %d, want 501 (no fabricated data)", name, w.Code)
		}
	}
}
