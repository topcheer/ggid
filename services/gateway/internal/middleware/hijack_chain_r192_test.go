package middleware

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#386 R192 sa-145/sa-146) the wrapper chain broke Hijack: every proxied
// WebSocket upgrade passing RequestLogger came back 502 because
// ResponseController could not walk the wrappers down to the real Hijacker.
// These tests pin the Unwrap chain and the gzip skips.
type hijackableRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

func TestLoggingWriter_UnwrapLetsHijackThrough(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	lw := &loggingResponseWriter{ResponseWriter: base}

	rc := http.NewResponseController(lw)
	if _, _, err := rc.Hijack(); err != nil {
		t.Fatalf("Hijack must reach the base writer via Unwrap, got: %v", err)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked")
	}
}

func TestGzipWriter_UnwrapChain(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	gw := &gzipResponseWriter{ResponseWriter: base}
	if _, _, err := (http.NewResponseController(gw)).Hijack(); err != nil {
		t.Fatalf("Hijack must reach the base writer via Unwrap, got: %v", err)
	}
}

func TestGzip_SkipsAppAndUpgrades(t *testing.T) {
	cases := []struct {
		name string
		path string
		hdr  map[string]string
	}{
		{"app path", "/app/myapp", map[string]string{"Accept-Encoding": "gzip"}},
		{"websocket upgrade", "/anything/ws", map[string]string{
			"Accept-Encoding": "gzip",
			"Connection":      "Upgrade",
			"Upgrade":         "websocket"}},
		{"event stream", "/anything/stream", map[string]string{
			"Accept-Encoding": "gzip",
			"Accept":          "text/event-stream"}},
	}
	for _, c := range cases {
		var reached bool
		h := Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached = true
			if _, wrapped := w.(*gzipResponseWriter); wrapped {
				t.Errorf("%s: writer must NOT be gzip-wrapped", c.name)
			}
		}))
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if !reached {
			t.Errorf("%s: handler not reached", c.name)
		}
	}
}
