package middleware

// (#144 R58) regression: PanicRecovery used http.Error - text/plain
// Content-Type with a JSON body, a double WriteHeader on partially
// streamed responses, and no request_id in logs or body.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanicRecovery_JSONEnvelopeWithRequestID(t *testing.T) {
	var chain http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})
	chain = PanicRecovery(chain)
	chain = RequestID(chain)

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Request-ID", "req-abc-123")
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
	var body struct {
		Error     string `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body must be valid JSON: %v (%s)", err, rec.Body.String())
	}
	if body.RequestID != "req-abc-123" {
		t.Fatalf("request_id must be echoed, got %q", body.RequestID)
	}
}

func TestPanicRecovery_HeadersAlreadySent_NoDoubleWrite(t *testing.T) {
	var chain http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: partial\n\n"))
		panic("mid-stream failure")
	})
	chain = PanicRecovery(chain)

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)

	// The streamed 200 must survive; the recovery must NOT append a
	// JSON error fragment or trigger a superfluous WriteHeader.
	if rec.Code != http.StatusOK {
		t.Fatalf("expected streamed 200 to survive, got %d", rec.Code)
	}
	if rec.Body.String() != "data: partial\n\n" {
		t.Fatalf("body must not be corrupted with a JSON fragment, got %q", rec.Body.String())
	}
}
