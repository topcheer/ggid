package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#715 R74 sa-39 P2-1/2/3) regression pins: three same-family validation
// gaps - incident resolve half missed the #119 R50 create-side caps, exports
// POST name missed the per-entry size cap (#702 capped only entry count),
// and the SIEM forwarder config left circuit-breaker/health fields unbounded
// (#639 bounded only four sibling fields).

func TestIncidentResolve_FieldCaps_R715(t *testing.T) {
	s := &HTTPServer{}

	// Oversized resolution_notes -> 400 before any store access.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/incidents/11111111-1111-1111-1111-111111111111/resolve",
		strings.NewReader(`{"resolution_notes":"`+strings.Repeat("x", 10<<10+1)+`"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	rr := httptest.NewRecorder()
	s.handleIncidents(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized resolution_notes: want 400, got %d body=%s", rr.Code, rr.Body.String())
	}

	// Oversized resolved_by -> 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/incidents/11111111-1111-1111-1111-111111111111/resolve",
		strings.NewReader(`{"resolved_by":"`+strings.Repeat("u", 256)+`"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	rr = httptest.NewRecorder()
	s.handleIncidents(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized resolved_by: want 400, got %d", rr.Code)
	}
}

func TestExportsNameCap_R715(t *testing.T) {
	s := &HTTPServer{}

	// Oversized name -> 400 (previously stored whole and echoed by GET list).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/exports",
		strings.NewReader(`{"name":"`+strings.Repeat("n", 256)+`","format":"csv"}`))
	rr := httptest.NewRecorder()
	s.handleExportsV2(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized export name: want 400, got %d", rr.Code)
	}

	// Bounded name still accepted (201).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/exports",
		strings.NewReader(`{"name":"`+strings.Repeat("n", 255)+`","format":"csv"}`))
	rr = httptest.NewRecorder()
	s.handleExportsV2(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("255-char export name: want 201, got %d", rr.Code)
	}
}

func TestSIEMConfig_CircuitBreakerBounds_R715(t *testing.T) {
	s := &HTTPServer{}

	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/siem-forwarder/config", strings.NewReader(body))
		req.Header.Set("X-Scopes", "platform:admin")
		rr := httptest.NewRecorder()
		s.handleSIEMForwarderConfig(rr, req)
		return rr
	}

	// Zero failure_threshold -> 400 (previously answered "updated").
	if rr := put(`{"circuit_breaker":{"enabled":true,"failure_threshold":0,"reset_timeout_seconds":60},"health_check_interval_seconds":30}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("failure_threshold 0: want 400, got %d", rr.Code)
	}
	// Negative reset timeout -> 400.
	if rr := put(`{"circuit_breaker":{"enabled":true,"failure_threshold":10,"reset_timeout_seconds":-5},"health_check_interval_seconds":30}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("reset_timeout -5: want 400, got %d", rr.Code)
	}
	// Zero health interval -> 400.
	if rr := put(`{"circuit_breaker":{"enabled":true,"failure_threshold":10,"reset_timeout_seconds":60},"health_check_interval_seconds":0}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("health_check_interval 0: want 400, got %d", rr.Code)
	}
	// Valid config -> 200 updated (retry_policy included: #639 bounds it).
	if rr := put(`{"retry_policy":{"max_retries":5,"backoff_seconds":30},"circuit_breaker":{"enabled":true,"failure_threshold":10,"reset_timeout_seconds":60},"health_check_interval_seconds":30}`); rr.Code != http.StatusOK {
		t.Fatalf("valid config: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
}
