package httpserver

// (#109 R46) Regression: ITDR composite-rule POST/PUT share range/enum
// validation; PUT 404s unknown ids instead of a silent 200.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestITDRComposite_Validation(t *testing.T) {
	s := &HTTPServer{}

	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/composite-rules", strings.NewReader(body))
		req.Header.Set("X-Scopes", "platform:admin") // (#663 R55) mutations now gated
		rr := httptest.NewRecorder()
		s.handleITDRComposite(rr, req)
		return rr.Code
	}

	// Negative min_signals -> 400.
	if c := post(`{"name":"x","signals":["s1"],"min_signals":-1}`); c != http.StatusBadRequest {
		t.Fatalf("POST min_signals=-1: got %d want 400 (#109)", c)
	}
	// min_signals > len(signals) -> 400.
	if c := post(`{"name":"x","signals":["s1"],"min_signals":5}`); c != http.StatusBadRequest {
		t.Fatalf("POST min_signals=5: got %d want 400 (#109)", c)
	}
	// Negative window -> 400.
	if c := post(`{"name":"x","signals":["s1"],"window_minutes":-5}`); c != http.StatusBadRequest {
		t.Fatalf("POST window_minutes=-5: got %d want 400 (#109)", c)
	}
	// Garbage severity -> 400.
	if c := post(`{"name":"x","signals":["s1"],"severity":"garbage"}`); c != http.StatusBadRequest {
		t.Fatalf("POST severity=garbage: got %d want 400 (#109)", c)
	}
	// Unknown action -> 400.
	if c := post(`{"name":"x","signals":["s1"],"actions":["rm -rf /"]}`); c != http.StatusBadRequest {
		t.Fatalf("POST action=rm: got %d want 400 (#109)", c)
	}
	// Valid minimal rule -> 201.
	if c := post(`{"name":"x","signals":["s1","s2"],"min_signals":2,"window_minutes":10,"severity":"high","actions":["alert"]}`); c != http.StatusCreated {
		t.Fatalf("POST valid: got %d want 201 (#109)", c)
	}

	// PUT unknown id -> 404 (previously silent 200).
	req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/composite-rules/no-such-id",
		strings.NewReader(`{"name":"y","signals":["s1"]}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#663 R55)
	rr := httptest.NewRecorder()
	s.handleITDRComposite(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("PUT unknown id: got %d want 404 (#109)", rr.Code)
	}

	// PUT negative min_signals -> 400.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/composite-rules/some-id",
		strings.NewReader(`{"name":"y","signals":["s1"],"min_signals":-2}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#663 R55) mutations now gated
	rr = httptest.NewRecorder()
	s.handleITDRComposite(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("PUT min_signals=-2: got %d want 400 (#109)", rr.Code)
	}
}
