package httpserver

// (#776 R502) siem-metrics and query-metrics used to serve hard-coded
// canned numbers as if measured. They must now answer 501 honestly, and
// must never regress to fabricated data.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

// (#778 R502) framework normalization parity with compliance_mapping: "SOC2 "
// and tail-space variants fold to the canonical key; oversize is rejected;
// months is clamped into 1..36 (echoed, not silently passed through).
func TestScoreHistory_FrameworkNormalizationAndMonthsClamp(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/score-history?framework=%20SOC2%20&months=-5", nil)
	w := httptest.NewRecorder()
	s.handleScoreHistory(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("normalized variant must pass: got %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Framework string           `json:"framework"`
		Months    int              `json:"months"`
		History   []map[string]any `json:"history"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Framework != "soc2" {
		t.Fatalf("framework not normalized: %q", resp.Framework)
	}
	if resp.Months != 6 {
		t.Fatalf("months not clamped: %d", resp.Months)
	}
	// (#754 R33) the history must be an explicit empty state - the old
	// hardcoded 72/76/88 scores were fabricated, never computed.
	if len(resp.History) != 0 {
		t.Fatalf("history must be empty until a real scoring source exists, got %d entries", len(resp.History))
	}

	oversize := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/score-history", nil)
	oversize.URL.RawQuery = "framework=" + strings.Repeat("a", 64)
	w2 := httptest.NewRecorder()
	s.handleScoreHistory(w2, oversize)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("oversize framework must 400, got %d", w2.Code)
	}
}
