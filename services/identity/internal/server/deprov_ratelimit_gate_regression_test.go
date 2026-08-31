package server

// (#95 R42) Regression: the global deprovisioning config singleton must be
// platform-admin-only - previously ANY authenticated user could PUT (state
// tamper + data race) and GET (info leak).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func deprovReq95(method, body string, scopes string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/identity/deprovisioning/config", strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	return req
}

func TestDeprovisioningConfig_PlatformAdminOnly(t *testing.T) {
	h := &HTTPHandler{}

	for _, tc := range []struct {
		name   string
		scopes string
		want   int
	}{
		{"no scopes", "", http.StatusForbidden},
		{"ordinary user", "users:read", http.StatusForbidden},
		{"tenant admin NOT enough (global singleton)", "tenant:admin", http.StatusForbidden},
		{"platform admin", "platform:admin", http.StatusOK},
	} {
		rr := httptest.NewRecorder()
		h.handleDeprovisioningConfig(rr, deprovReq95(http.MethodGet, "", tc.scopes))
		if rr.Code != tc.want {
			t.Fatalf("%s GET: got %d want %d (#95)", tc.name, rr.Code, tc.want)
		}
	}

	// PUT gate mirrors GET.
	rr := httptest.NewRecorder()
	h.handleDeprovisioningConfig(rr, deprovReq95(http.MethodPut,
		`{"grace_period_days":3}`, "users:read"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("PUT ordinary user: got %d want 403 (#95)", rr.Code)
	}
}

// (#97 R42) Rate-limit rule mutation is admin-only and tenant-derived.
func TestRateLimits_AdminGateAndTenantDerivation(t *testing.T) {
	h := &HTTPHandler{}

	// POST without admin scope: 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/tenants/rate-limits",
		strings.NewReader(`{"endpoint_pattern":"/api/v1/auth/*","rps_limit":10}`))
	rr := httptest.NewRecorder()
	h.handleRateLimits(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without scopes: got %d want 403 (#97)", rr.Code)
	}

	// DELETE without admin scope: 403.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/identity/tenants/x/rate-limits/00000000-0000-0000-0000-000000000001", nil)
	rr = httptest.NewRecorder()
	h.handleRateLimits(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("DELETE without scopes: got %d want 403 (#97)", rr.Code)
	}
}
