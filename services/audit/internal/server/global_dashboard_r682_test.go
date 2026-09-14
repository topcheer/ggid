package httpserver

// (#682 R63) global audit dashboard is platform-only cross-tenant;
// tenant:admin gets a tenant-filtered view; threats dashboard requires
// platform:admin outright.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGlobalDashboards_PlatformGate_R63(t *testing.T) {
	s := &HTTPServer{}

	// Face 2: threats dashboard - no scope -> 403 BEFORE any DB read
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/threats/dashboard", nil)
	s.handleGlobalThreatDashboard(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("threats no-scope: want 403, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	req.Header.Set("X-Scopes", "platform:admin")
	s.handleGlobalThreatDashboard(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("threats platform:admin must pass the gate, got %d", rr.Code)
	}

	// Face 1: global audit dashboard - plain caller -> 403
	rr = httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit/global", nil)
	s.handleGlobalAuditDashboard(rr, req2)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("audit global no-scope: want 403, got %d", rr.Code)
	}
	// tenant:admin without verifiable tenant header -> 403 (no bare-mux leak)
	rr = httptest.NewRecorder()
	req2.Header.Set("X-Scopes", "tenant:admin")
	s.handleGlobalAuditDashboard(rr, req2)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("audit global tenant:admin no-tenant: want 403, got %d", rr.Code)
	}
}
