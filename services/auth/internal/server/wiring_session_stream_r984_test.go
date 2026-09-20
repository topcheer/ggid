package server

// (#984 R67) /api/v1/auth/sessions/stream used to be a fabricated SSE stub:
// it set event-stream headers, emitted one {"status":"streaming"} event
// and returned. Pin the honest 501.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionStream_NotImplemented_R984(t *testing.T) {
	h := &Handler{}
	w := httptest.NewRecorder()
	h.handleSessionStream(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions/stream", nil))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 honest not-implemented, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal("must not pretend to be an event stream")
	}
}

func TestSessionStream_MethodGuard_R984(t *testing.T) {
	h := &Handler{}
	w := httptest.NewRecorder()
	h.handleSessionStream(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/stream", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}
