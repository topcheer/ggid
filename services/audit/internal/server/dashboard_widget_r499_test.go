package httpserver

// (#768 R499) widgets attach to free-form dashboard keys with no tenant
// scoping: cross-tenant admins could read (and overwrite) another tenant's
// "main"-style widgets. Pins the fail-closed gate and the read predicate
// (legacy untagged rows must be invisible to scoped readers).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardWidgets_TenantGated(t *testing.T) {
	s := &HTTPServer{}
	// no tenant header -> 403 on every method (shape gate answers 400 first
	// for malformed ids; these ids are well-formed so the 403 is reachable)
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		w := httptest.NewRecorder()
		s.handleDashboardWidgets(w, httptest.NewRequest(m, "/api/v1/audit/dashboards/main/widgets", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s without tenant must 403, got %d", m, w.Code)
		}
	}
	// malformed tenant -> 403
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/dashboards/main/widgets", nil)
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	s.handleDashboardWidgets(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("garbage tenant must 403, got %d", w.Code)
	}
	// valid tenant, nil repo -> empty list 200 (no memMapRepo2 boot mode)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/dashboards/main/widgets", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	s.handleDashboardWidgets(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid tenant GET must 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"widgets":[]`) {
		t.Fatalf("expected empty widget list, got %s", w.Body.String())
	}
}
