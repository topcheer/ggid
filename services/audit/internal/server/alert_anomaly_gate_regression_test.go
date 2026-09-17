package httpserver

// (#101/#103 R44) Regression: the alert config global singleton is
// platform-admin-only (any tenant:admin previously disabled alerting for all
// tenants or redirected the webhook), and anomaly rules are tenant-scoped
// (previously no tenant dimension at all - cross-tenant rule injection and
// deletion).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertConfig_PlatformAdminOnly(t *testing.T) {
	s := &HTTPServer{}

	for _, tc := range []struct {
		name   string
		scopes string
		want   int
	}{
		{"no scopes", "", http.StatusForbidden},
		{"tenant admin NOT enough (global singleton)", "tenant:admin", http.StatusForbidden},
		{"platform admin", "platform:admin", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/alerts/config", nil)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		s.handleAlertConfig(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#101)", tc.name, rr.Code, tc.want)
		}
	}

	// Test dispatch shares the gate.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/alerts/test", nil)
	rr := httptest.NewRecorder()
	s.handleAlertTest(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("alerts/test without scopes: got %d want 403 (#101)", rr.Code)
	}
}

func TestAnomalyRules_TenantScoping(t *testing.T) {
	s := &HTTPServer{}

	// POST without tenant context: 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/rules",
		strings.NewReader(`{"name":"r","action":"user.login"}`))
	rr := httptest.NewRecorder()
	s.handleAnomalyRules(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without tenant: got %d want 403 (#103)", rr.Code)
	}

	// POST with tenant: 201 and stamped tenant_id.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/rules",
		strings.NewReader(`{"name":"r","action":"user.login"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) mutations require admin scope
	rr = httptest.NewRecorder()
	s.handleAnomalyRules(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST with tenant: got %d want 201 (#103)", rr.Code)
	}

	// GET with a different tenant sees none of tenant-1's rules.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/rules", nil)
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	rr = httptest.NewRecorder()
	s.handleAnomalyRules(rr, req)
	if rr.Code != http.StatusOK || strings.Count(rr.Body.String(), "11111111") != 0 {
		t.Fatalf("GET other tenant must not see tenant-1 rules (#103): %d %s", rr.Code, rr.Body.String())
	}

	// DELETE without ownership: 404.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/audit/rules?id=not-a-real-id", nil)
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) admin gate first; ownership 404 enforced past it
	rr = httptest.NewRecorder()
	s.handleAnomalyRules(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("DELETE non-owned: got %d want 404 (#103)", rr.Code)
	}
}
