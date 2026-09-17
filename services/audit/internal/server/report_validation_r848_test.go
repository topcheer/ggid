package httpserver

// (#848 R57) regression pins:
//  1. report download must honor resolveValidatedTenant's ok - the error
//     envelope is already committed on false; continuing used to append a
//     404 after the 400/403 (double write + nil-tenant store query).
//  2. report generate framework/format whitelist: framework is echoed into
//     the stored report JSON, quotes/backslashes injected arbitrary keys
//     into an exported compliance artifact (extends #506 F5).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReportDownload_TenantFailureNoDoubleWrite_R848(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/reports/download?id=x", nil)
	// No X-Tenant-ID: resolveValidatedTenant writes a 400 and returns false.
	rr := httptest.NewRecorder()
	s.handleReportDownload(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing tenant must surface the resolver's 400, got %d: %s", rr.Code, rr.Body.String())
	}
	// Exactly ONE JSON envelope: the old bug appended a second "report not
	// found" object after the committed error response.
	var env map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("response must be a single parseable JSON envelope (no double write), got: %q", rr.Body.String())
	}
	if strings.Count(rr.Body.String(), `"error"`) != 1 {
		t.Fatalf("exactly one error envelope expected, body: %q", rr.Body.String())
	}
}

func TestReportGenerate_FrameworkInjectionRejected_R848(t *testing.T) {
	s := &HTTPServer{}
	body := `{"framework":"x\",\"injected\":\"1","from_date":"","to_date":"","format":"json"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/reports/generate", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.handleReportGenerate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("quote-bearing framework must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestReportGenerate_BadFormatRejected_R848(t *testing.T) {
	s := &HTTPServer{}
	body := `{"framework":"soc2","format":"xml"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/reports/generate", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.handleReportGenerate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("format outside {json,csv,pdf} must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestReportGenerate_ValidDefaultsStillPass_R848(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/reports/generate", strings.NewReader(`{}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.handleReportGenerate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("empty body (defaults soc2/json) must stay 200, got %d: %s", rr.Code, rr.Body.String())
	}
}
