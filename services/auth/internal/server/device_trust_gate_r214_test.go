package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#415 R214) device-trust report + trust-score are management-plane
// surfaces: both arms require admin scope (the store has no user
// linkage, so unauthenticated-to-owner access would let any tenant
// user overwrite/read any device's posture record).
func TestDeviceTrustAdminGate(t *testing.T) {
	h := &Handler{}

	// Non-admin POST report -> 403.
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/devices/dev-1/report",
		strings.NewReader(`{"managed":true,"trust_score":100}`))
	rr := httptest.NewRecorder()
	h.handleDeviceReport(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("report without admin scope: got %d want 403 (#415)", rr.Code)
	}

	// Non-admin GET trust-score -> 403.
	req = httptest.NewRequest(http.MethodGet,
		"/api/v1/auth/devices/dev-1/trust-score", nil)
	rr = httptest.NewRecorder()
	h.handleDeviceTrustScore(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("trust-score without admin scope: got %d want 403 (#415)", rr.Code)
	}

	// Admin passes the gate (nil repo is guarded downstream).
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleDeviceTrustScore(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("admin trust-score must pass the gate (#415)")
	}
}
