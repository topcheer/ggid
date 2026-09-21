package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#1000 R77) fabricated-output family round 4, SAML SLO legs: both /saml/slo
// and /saml/idp/slo used to answer 200 {"status":"success","message":"logout
// processed"} without verifying the LogoutRequest signature, terminating any
// session, or returning a LogoutResponse - a federated SP recorded a
// successful IdP logout while every session/token stayed alive. Both now
// answer an honest 501, and neither IdP metadata surface advertises
// SingleLogoutService anymore.
func TestSAMLSLO_Honest501_R1000(t *testing.T) {
	// The SLO closures only touch the request and the package-level JSON
	// helpers, so the full handler graph stands up with nil dependencies.
	h := buildHandler(nil, nil, nil, nil, nil, nil)

	for _, tc := range []struct {
		name string
		path string
	}{
		{"sp-slo", "/saml/slo?SAMLRequest=pZLLbsIwEEVPBe0keK"},
		{"idp-slo", "/saml/idp/slo?SAMLRequest=pZLLbsIwEEVPBe0keK"},
		{"sp-slo-response", "/saml/slo?SAMLResponse=pZLLbsIwEEVPBe0keK"},
		{"idp-slo-response", "/saml/idp/slo?SAMLResponse=pZLLbsIwEEVPBe0keK"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotImplemented {
			t.Errorf("%s: expected 501, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "success") || strings.Contains(rr.Body.String(), "logout processed") {
			t.Errorf("%s: fabricated success confirmation leaked in 501 body", tc.name)
		}
	}

	// Missing both parameters still answers 400.
	req := httptest.NewRequest(http.MethodGet, "/saml/slo", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("missing SAMLRequest/SAMLResponse: expected 400, got %d", rr.Code)
	}
}

// TestSAMLMetadata_NoSLOAdvertisement_R1000 pins the contract-side fix: the
// hand-written IdP metadata no longer contains SingleLogoutService, so new SP
// integrations stop receiving a false logout endpoint.
func TestSAMLMetadata_NoSLOAdvertisement_R1000(t *testing.T) {
	meta := samlMetadata("https://idp.example.com", "https://idp.example.com")
	if strings.Contains(meta, "SingleLogoutService") {
		t.Error("samlMetadata still advertises SingleLogoutService")
	}
	if strings.Contains(meta, "/saml/slo") {
		t.Error("samlMetadata still points at the /saml/slo endpoint")
	}
	if !strings.Contains(meta, "SingleSignOnService") {
		t.Error("samlMetadata lost SingleSignOnService (SSO must stay advertised)")
	}
}
