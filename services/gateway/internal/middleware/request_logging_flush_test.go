package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#377 R181) loggingResponseWriter must forward Flush() so SSE/streaming
// responses through RequestLogger are not buffered in ~4KB bufio chunks.
type flushRecorder struct {
	http.ResponseWriter
	flushed int
}

func (f *flushRecorder) Flush() { f.flushed++ }

func TestRequestLogger_ForwardsFlush(t *testing.T) {
	rec := &flushRecorder{ResponseWriter: httptest.NewRecorder()}
	var inner http.ResponseWriter // the wrapper under test
	inner = rec

	handler := RequestLogger(NewStructuredLogger("test"))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("handler received a non-Flusher ResponseWriter through RequestLogger - SSE would stall")
		}
		f.Flush()
	}))

	handler.ServeHTTP(inner, httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token-events/stream", nil))
	if rec.flushed == 0 {
		t.Fatal("Flush() did not propagate to the underlying writer")
	}
}
