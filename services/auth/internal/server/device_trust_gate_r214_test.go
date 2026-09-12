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

	// (#458 R246) the zero-ownership store is platform-only now:
	// tenant:admin -> 403, platform:admin passes (nil repo guarded downstream).
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleDeviceTrustScore(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin must be 403 on zero-ownership store, got %d (#458)", rr.Code)
	}
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	h.handleDeviceTrustScore(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("platform:admin trust-score must pass the gate (#458)")
	}
}

// (#534 B4 R310) malformed path (empty device id) answers 400; an unknown
// device answers an honest 404 instead of a fabricated all-zeros trust
// record (the #53 echo family).
func TestDeviceTrust_MalformedAndUnknown_R310(t *testing.T) {
	h := &Handler{}
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Scopes", "platform:admin")
		rr := httptest.NewRecorder()
		h.handleDeviceTrustScore(rr, req)
		return rr.Code
	}
	if got := get("/api/v1/auth/devices//trust-score"); got != http.StatusBadRequest {
		t.Fatalf("empty device id must answer 400, got %d (#534 B4 R310)", got)
	}
	if got := get("/api/v1/auth/devices/no-such-device/trust-score"); got != http.StatusNotFound {
		t.Fatalf("unknown device must answer 404, got %d (#534 B4 R310)", got)
	}
}
