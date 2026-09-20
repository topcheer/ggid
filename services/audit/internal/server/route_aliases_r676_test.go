package httpserver

// (#676 R60) console route-drift family: the five console faces must be
// REACHABLE (no more 404-masked dead buttons), real where real logic exists,
// honest 501 where the mutation would be fabricated over stub data.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r676Req(method, path, tenant string, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("X-Tenant-ID", tenant)
	r.Header.Set("X-Scopes", "platform:admin")
	return r
}

func TestRouteAliases_R676(t *testing.T) {
	s := &HTTPServer{}
	// anomalies collection: honest 501 (#999 R72) - the detector reuse
	// previously fed the console 4 hardcoded fake incidents
	rr := httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodGet, "/api/v1/audit/anomalies", "t1", ""))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("anomalies GET: want 501, got %d", rr.Code)
	}
	// triage actions: honest 501 (not 404)
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodPost, "/api/v1/audit/anomalies/a1/dismiss", "t1", "{}"))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("anomalies dismiss: want 501, got %d", rr.Code)
	}
	// rules PATCH: not-found honest 404 (route reachable, ownership enforced)
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodPatch, "/api/v1/audit/rules/no-such", "t1", `{"enabled":true}`))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("rules PATCH unknown: want 404, got %d", rr.Code)
	}
	// pii-scan results: honest 501
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodGet, "/api/v1/audit/pii-scan/results", "t1", ""))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("pii results: want 501, got %d", rr.Code)
	}
	// correlation analyze: honest 501
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodPost, "/api/v1/audit/correlation/analyze", "t1", "{}"))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("correlation analyze: want 501, got %d", rr.Code)
	}
	// correlation rules DELETE: reachable (404 unknown id)
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodDelete, "/api/v1/audit/correlation/rules/no-such", "t1", ""))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("corr DELETE unknown: want 404, got %d", rr.Code)
	}
}

func TestCorrelationRuleDelete_R676(t *testing.T) {
	s := &HTTPServer{}
	corrRuleMu.Lock()
	orig := corrRules
	corrRules = []CorrelationRule{{ID: "cr-x1", TenantID: "t1", Enabled: true}}
	corrRuleMu.Unlock()
	defer func() { corrRuleMu.Lock(); corrRules = orig; corrRuleMu.Unlock() }()

	rr := httptest.NewRecorder()
	s.handleAuditRouteTree(rr, r676Req(http.MethodDelete, "/api/v1/audit/correlation/rules/cr-x1", "t1", ""))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("owning tenant DELETE: want 204, got %d", rr.Code)
	}
	// cross-tenant delete denied (plain tenant caller, no platform bypass)
	corrRuleMu.Lock()
	corrRules = []CorrelationRule{{ID: "cr-x2", TenantID: "t-other", Enabled: true}}
	corrRuleMu.Unlock()
	rr = httptest.NewRecorder()
	req := r676Req(http.MethodDelete, "/api/v1/audit/correlation/rules/cr-x2", "t1", "")
	req.Header.Set("X-Scopes", "tenant:admin") // (#826 R48) admin scope; cross-tenant 404 still enforced past the gate
	s.handleAuditRouteTree(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant DELETE: want 404, got %d", rr.Code)
	}
}
