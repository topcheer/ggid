package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// (#327 R141) SSE regression: wrapping a handler in PanicRecovery (and
// RequestLogger, which shares responseWriter) must not break the
// http.Flusher type assertion - embedding the http.ResponseWriter
// interface does not promote Flush, and the oauth /token-events SSE
// endpoint returned a hard 501 until Flush forwarding was added.
func TestPanicRecovery_PreservesFlusher(t *testing.T) {
	// The handler runs on the server's goroutine, and the client's Get
	// returns as soon as the headers arrive - which is the Flush itself.
	// So the mark is set before the Flush, as an atomic, and the body is
	// read to its end (the handler has returned) before it is read back.
	var sawFlush atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			// Not the test's goroutine: no Fatal here.
			t.Error("http.Flusher assertion failed behind PanicRecovery(RequestID(...))")
			return
		}
		sawFlush.Store(true)
		flusher.Flush()
	})

	srv := httptest.NewServer(PanicRecovery(RequestID(handler)))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if !sawFlush.Load() {
		t.Fatal("handler never flushed")
	}
}

// A panic AFTER a flush must not attempt a second WriteHeader (the
// response is already on the wire) - and the flush must have marked
// headersSent so the recovery knows.
func TestPanicRecovery_FlushThenPanic_NoDoubleWrite(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatalf("http.Flusher assertion failed behind PanicRecovery")
		}
		flusher.Flush()
		panic("after flush")
	})

	rec := httptest.NewRecorder()
	wrapped := PanicRecovery(handler)
	// The recorder's own Flush must propagate through the wrapper.
	func() {
		defer func() {}() // PanicRecovery recovers internally
		wrapped.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if rec.Code != http.StatusOK {
		t.Fatalf("flushed response status must stand, got %d", rec.Code)
	}
}
