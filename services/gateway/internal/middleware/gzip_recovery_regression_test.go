package middleware

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#178 R71) Regression: Close() used to Flush() the compress/gzip writer
// without ever calling Close - the CRC32/ISIZE trailer is written ONLY by
// Close, so every compressed response ended mid-stream (curl --compressed:
// "unexpected end of file"). Decompressing the response body must succeed.
func TestGzip_CompletesTrailer(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("gzip trailer regression payload ", 64)))
	})
	req := httptest.NewRequest("GET", "/health", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()

	Gzip(handler).ServeHTTP(w, req)

	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding gzip, got %q", w.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	body, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("decompress (trailer missing => unexpected EOF): %v", err)
	}
	if len(body) == 0 || !strings.Contains(string(body), "trailer regression") {
		t.Fatalf("unexpected decompressed body %q", string(body[:min(64, len(body))]))
	}
}

// (#178 R71) Regression: a panic AFTER bytes were already streamed must not
// append the 500 JSON envelope into the partial body (the gateway copy had
// drifted from pkg/middleware's headersSent guard).
func TestPanicRecovery_MidStreamNoCorruption(t *testing.T) {
	streaming := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("data: first-event\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		panic("mid-stream panic")
	})

	logger := NewStructuredLogger("test")
	req := httptest.NewRequest("GET", "/api/v1/oauth/token-events/stream", nil)
	w := httptest.NewRecorder()

	PanicRecovery(logger)(streaming).ServeHTTP(w, req)

	body := w.Body.String()
	if strings.Contains(body, "internal server error") {
		t.Fatalf("500 envelope appended into streamed body: %q", body)
	}
	if !strings.Contains(body, "first-event") {
		t.Fatalf("partial stream body lost: %q", body)
	}
	if w.Code != http.StatusOK {
		t.Errorf("status must stay 200 once streamed, got %d", w.Code)
	}
}

// (#178 R71) Regression: Write() must record headerSet - a handler using the
// implicit 200 (no WriteHeader) previously scored headerSet=false, so the
// timeout branch appended the 504 JSON onto a partial implicit-200 body.
func TestTimeoutResponseWriter_WriteSetsHeaderSet(t *testing.T) {
	rec := httptest.NewRecorder()
	tw := &timeoutResponseWriter{ResponseWriter: rec}
	if _, err := tw.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	if !tw.headerSet {
		t.Fatal("Write() must set headerSet (implicit header snapshot)")
	}
}
