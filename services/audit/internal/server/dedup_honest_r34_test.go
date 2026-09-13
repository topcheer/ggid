package httpserver

// (#601 R34) the dedup endpoint used to return hardcoded counts
// (15420/3120) + fabricated per-type examples and 200. It must fail
// honestly: 501, and the word "removed" only in the negation.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEventDeduplicate_Honest501(t *testing.T) {
	s := &HTTPServer{}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/events/deduplicate",
		bytes.NewReader([]byte(`{"strategy":"exact","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-02T00:00:00Z"}`)))
	s.handleEventDeduplicate(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("must be honest 501, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "15420") || strings.Contains(w.Body.String(), "3120") {
		t.Fatal("fabricated counts must be gone")
	}
}

// (#609 R37) envelope canon: the 501 must use the nested writeJSONError
// shape ({"error":{"code","message"}}) like the handler's own 400/405 arms.
func TestEventDeduplicate_NestedEnvelope(t *testing.T) {
	s := &HTTPServer{}
	w := httptest.NewRecorder()
	s.handleEventDeduplicate(w, httptest.NewRequest(http.MethodPost, "/api/v1/audit/events/deduplicate",
		bytes.NewReader([]byte(`{"strategy":"exact"}`))))
	if !strings.Contains(w.Body.String(), `"message"`) {
		t.Fatalf("501 must use nested error envelope, got: %s", w.Body.String())
	}
}
