package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#988 R69) pin: metricsRecorder must pass Flush through, else mounting
// MetricsMiddleware breaks SSE/streaming responses through the gateway
// (same regression class as the sibling recorders in this package:
// statusRecorder, loggingResponseWriter, usageStatusWriter, recoverWriter).
func TestMetricsMiddleware_FlushPassthrough_r988(t *testing.T) {
	var downstreamFlushed, handlerFlushed bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
			handlerFlushed = true
		} else {
			t.Error("handler wrapped by MetricsMiddleware lost http.Flusher — SSE would buffer")
		}
	})

	rec := httptest.NewRecorder()
	wrapped := &flushDetectRecorder{ResponseRecorder: rec, onFlush: func() { downstreamFlushed = true }}
	MetricsMiddleware(inner).ServeHTTP(wrapped, httptest.NewRequest("GET", "/stream", nil))

	if !handlerFlushed {
		t.Fatal("Flusher assertion failed inside handler")
	}
	if !downstreamFlushed {
		t.Fatal("Flush did not propagate to the underlying writer")
	}
}

type flushDetectRecorder struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (f *flushDetectRecorder) Flush() {
	f.onFlush()
	f.ResponseRecorder.Flush()
}
