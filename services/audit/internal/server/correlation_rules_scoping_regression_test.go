package httpserver

// (#107 R46) Regression: correlation rules are tenant-scoped (previously a
// tenant-less global list - the unfixed twin of #103 anomaly rules; the
// second listing path in missing_handlers.go included), and creation
// validates threshold sign + time_window duration.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCorrelationRules_TenantScoping(t *testing.T) {
	s := &HTTPServer{}

	// POST without tenant: 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/correlation/rules",
		strings.NewReader(`{"event_pattern":"failed_login","threshold":5}`))
	rr := httptest.NewRecorder()
	s.handleCorrelationRules(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without tenant: got %d want 403 (#107)", rr.Code)
	}

	// POST with tenant: 201 and stamped tenant_id.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/correlation/rules",
		strings.NewReader(`{"event_pattern":"failed_login","threshold":5}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) mutations require admin scope
	rr = httptest.NewRecorder()
	s.handleCorrelationRules(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST with tenant: got %d want 201 (#107): %s", rr.Code, rr.Body.String())
	}

	// POST with negative threshold: 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/correlation/rules",
		strings.NewReader(`{"event_pattern":"x","threshold":-3}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) mutations require admin scope
	rr = httptest.NewRecorder()
	s.handleCorrelationRules(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST negative threshold: got %d want 400 (#107)", rr.Code)
	}

	// POST with garbage time_window: 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/correlation/rules",
		strings.NewReader(`{"event_pattern":"x","threshold":5,"time_window":"whenever"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) mutations require admin scope
	rr = httptest.NewRecorder()
	s.handleCorrelationRules(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST bad time_window: got %d want 400 (#107)", rr.Code)
	}

	// GET with a different tenant sees none of tenant-1's rules.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/correlation/rules", nil)
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	rr = httptest.NewRecorder()
	s.handleCorrelationRules(rr, req)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "11111111") {
		t.Fatalf("GET other tenant must not see tenant-1 rules (#107): %d %s", rr.Code, rr.Body.String())
	}
}
