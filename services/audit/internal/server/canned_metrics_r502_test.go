package httpserver

// (#776 R502) siem-metrics and query-metrics used to serve hard-coded
// canned numbers as if measured. They must now answer 501 honestly, and
// must never regress to fabricated data.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSIEMMetrics_NoCannedData_501(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/siem/metrics", nil)
	w := httptest.NewRecorder()
	s.handleSIEMMetrics(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501, got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// The canned shape must be gone: no fabricated forwarding counts.
	for _, key := range []string{"forwarded", "failed", "destinations", "success_rate"} {
		if _, ok := body[key]; ok {
			t.Fatalf("fabricated key %q present in 501 body", key)
		}
	}
}

func TestQueryMetrics_NoCannedData_501(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/query-metrics", nil)
	w := httptest.NewRecorder()
	s.handleQueryMetrics(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501, got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"avg_query_time_ms", "slow_queries", "index_hit_rate", "total_queries_today"} {
		if _, ok := body[key]; ok {
			t.Fatalf("fabricated key %q present in 501 body", key)
		}
	}
}

func TestSIEMMetrics_MethodNotAllowed(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/siem/metrics", nil)
	w := httptest.NewRecorder()
	s.handleSIEMMetrics(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}
