package middleware

// (R154) regression: SSE requests (Accept: text/event-stream) must be exempt
// from the absolute request deadline - token-events/threat-feed streams were
// cleanly severed every 30s at the first heartbeat (sa-4 found, sa-5 verified
// P2; R71 had fixed only the buffering half).

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTimeoutMiddleware_SSEStreamExempt(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("recorder must support flushing")
		}
		// If the deadline applied, r.Context() would cancel at 100ms and
		// this select would return before the second heartbeat fires.
		for i := 0; i < 3; i++ {
			select {
			case <-r.Context().Done():
				t.Errorf("SSE stream context cancelled at heartbeat %d - deadline wrongly applied", i)
				return
			case <-time.After(60 * time.Millisecond):
				w.Write([]byte(": heartbeat\n\n"))
				flusher.Flush()
			}
		}
	})

	mw := TimeoutMiddleware(&TimeoutConfig{Default: 100 * time.Millisecond})(handler)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token-events/stream", nil)
	req.Header.Set("Accept", "text/event-stream")
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		mw.ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not complete - deadline may have hijacked the response")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 stream, got %d", rec.Code)
	}
}

func TestTimeoutMiddleware_RegularRequestStillTimesOut(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		w.WriteHeader(http.StatusOK)
	})
	mw := TimeoutMiddleware(&TimeoutConfig{Default: 50 * time.Millisecond})(handler)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()

	finished := make(chan struct{})
	go func() {
		mw.ServeHTTP(rec, req)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("middleware did not return")
	}
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("non-stream request must still receive 504 on deadline, got %d", rec.Code)
	}
}

// (#469 leg d R264) the SSE exemption is route-table based: a non-stream
// route cannot opt out of the deadline by sending the SSE Accept header.
func TestTimeoutMiddleware_SSEHeaderAloneNotExempt(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		w.WriteHeader(http.StatusOK)
	})
	mw := TimeoutMiddleware(&TimeoutConfig{Default: 50 * time.Millisecond})(handler)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/events/export", nil)
	req.Header.Set("Accept", "text/event-stream") // forged
	rec := httptest.NewRecorder()

	finished := make(chan struct{})
	go func() {
		mw.ServeHTTP(rec, req)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("middleware did not return")
	}
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("forged SSE header on non-stream route must still 504, got %d", rec.Code)
	}
}
