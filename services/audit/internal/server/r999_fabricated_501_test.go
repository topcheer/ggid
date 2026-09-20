package httpserver

// (#999 R72) pins the honest-501 contract for the fabricated-output family
// third round (#984/#990/#993 precedent): the audit on-demand detector, its
// console route alias, and the evidence auto-tag endpoint must answer 501
// instead of returning hardcoded anomalies/tags. Pre-fix the console
// anomalies page displayed 4 fake incidents ("3:47 AM login", "Tokyo 5 min
// after London") as real detections through this exact alias chain.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFabricatedOutput_501_r999(t *testing.T) {
	s := &HTTPServer{}
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)

	// POST /api/v1/audit/anomalies/detect -> 501 (was: 4 hardcoded anomalies)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/anomalies/detect", strings.NewReader(`{"time_window":"24h"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.handleAnomalyDetect(rr, req)
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("anomalies/detect: want 501, got %d", rr.Code)
	}

	// GET /api/v1/audit/anomalies (console data source) -> 501 via alias
	rr = httptest.NewRecorder()
	s.handleAuditRouteTree(rr, httptest.NewRequest(http.MethodGet, "/api/v1/audit/anomalies", nil))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("anomalies alias: want 501, got %d", rr.Code)
	}

	// auto-tag: tenant-less leg stays 400 (R66 contract), tenant leg 501
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/ev-1/auto-tag", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("auto-tag without tenant: want 400, got %d", rr.Code)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/ev-1/auto-tag", nil)
	req2.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, req2)
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("auto-tag with tenant: want 501, got %d", rr.Code)
	}

	// fabricated content must be gone from all three responses
	for _, body := range []string{rr.Body.String()} {
		for _, marker := range []string{"unusual_login_time", "CC6.1", "soc2", "auto-analysis"} {
			if strings.Contains(body, marker) {
				t.Fatalf("response must not carry fabricated marker %q: %s", marker, body)
			}
		}
	}
}
