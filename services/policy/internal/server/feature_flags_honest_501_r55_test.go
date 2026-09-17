package httpserver

// (R55 #NEW) the GET arm used to fabricate six feature flags plus a
// time.Now()-refreshed "admin@GGID just changed dpop_tokens" audit trail
// with no backing store. Honest 501 now (#838 fabricated-reads precedent);
// the PUT echo stub belongs to the #53/#807 cluster.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFeatureFlagsGet_Honest501_R55(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policy/feature-flags", nil)
	w := httptest.NewRecorder()
	s.handleFeatureFlags(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("fabricated flags read must 501, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "webauthn_login") ||
		strings.Contains(w.Body.String(), "dpop_tokens") ||
		strings.Contains(w.Body.String(), "admin@GGID") {
		t.Fatal("no fabricated flag/audit content may remain in the response")
	}
}

func TestFeatureFlagsPut_ArmUntouched_R55(t *testing.T) {
	// PUT keeps its admin gate (#53 family owns the echo-stub leg): no
	// admin scope must still 403, not 501 - proves the fix did not spill
	// into the other arm.
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/policy/feature-flags",
		strings.NewReader(`{"name":"x","enabled":true}`))
	w := httptest.NewRecorder()
	s.handleFeatureFlags(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("PUT admin gate must keep 403, got %d", w.Code)
	}
}
