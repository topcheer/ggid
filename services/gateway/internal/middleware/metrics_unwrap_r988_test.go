package middleware

// (#988 R69 follow-up) pin: MetricsMiddleware's metricsRecorder must expose
// Unwrap so http.ResponseController can reach the real Hijacker.
// httputil.ReverseProxy's protocol switch (every proxied WebSocket upgrade,
// incl. the ZTNA /app/{slug}/* routes) does rc := http.NewResponseController(
// rw); rc.Hijack() and walks the Unwrap chain. Pre-fix, the walk died at the
// freshly-mounted metricsRecorder (only Flush had been added) and every
// proxied WS upgrade returned 502 "can't switch protocols using non-Hijacker
// ResponseWriter". Same chain family as hijack_chain_r192_test.go (#386).

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Leg 1: exact production nesting recoverWriter{metricsRecorder{base}}
// (mounted order RequestID -> Metrics -> PanicRecovery).
func TestMetricsRecorder_UnwrapLetsHijackThrough_r988(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	mr := &metricsRecorder{ResponseWriter: base, status: 200}
	rw := &recoverWriter{ResponseWriter: mr}

	if _, _, err := (http.NewResponseController(rw)).Hijack(); err != nil {
		t.Fatalf("Hijack must reach the base writer via Unwrap, got: %v", err)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked")
	}
}

// Leg 2: mounted MetricsMiddleware(PanicRecovery(handler)) over a hijackable
// base writer, driven by ServeHTTP directly (no real network).
func TestMetricsMiddleware_StackHijackViaResponseController_r988(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	var hijackErr error
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		hijackErr = err
	})
	logger := NewStructuredLogger("pin")
	stack := MetricsMiddleware(PanicRecovery(logger)(inner))
	stack.ServeHTTP(base, httptest.NewRequest("GET", "/ws", nil))
	if hijackErr != nil {
		t.Fatalf("ResponseController.Hijack through mounted MetricsMiddleware stack: %v", hijackErr)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked through the mounted stack")
	}
}
