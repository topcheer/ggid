package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#1004 R79) fabricated-output family round 5: attribute-governance
// answered 6 hardcoded PII-governance rows (ssn/email/phone/date_of_birth/
// home_address/salary with invented access frequencies, admin@ggid.dev
// last-accessed stamps, and a fabricated 94.5% compliance figure) from a
// live route with zero gate. It now answers an honest 501 per the #999
// canon; the fabricated types are gone (verified by compilation).
func TestAttributeGovernanceHonest501_R1004(t *testing.T) {
	h := &HTTPHandler{}

	// GET -> 501, no fabricated markers in the body.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/attribute-governance", nil)
	rr := httptest.NewRecorder()
	h.handleAttributeGovernance(rr, req)
	if rr.Code != http.StatusNotImplemented {
		t.Errorf("expected 501, got %d: %s", rr.Code, rr.Body.String())
	}
	for _, marker := range []string{"ssn", "salary", "ggid.dev", "94.5", "sensitive_attributes", "policy_compliance_pct", "total_attributes"} {
		if strings.Contains(rr.Body.String(), marker) {
			t.Errorf("fabricated marker %q leaked in 501 body", marker)
		}
	}

	// Non-GET still 405 ahead of the 501.
	reqM := httptest.NewRequest(http.MethodPost, "/api/v1/identity/attribute-governance", nil)
	rrM := httptest.NewRecorder()
	h.handleAttributeGovernance(rrM, reqM)
	if rrM.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: expected 405, got %d", rrM.Code)
	}
}
