package middleware

// (#991 R70) pin: CircuitMiddleware's circuitResponseWriter must expose
// Unwrap so http.ResponseController can reach the real Hijacker. The wrapper
// sits on EVERY canonical /api/v1/* proxied request (router.go matchBackend
// + serveProxiedWithGuards), so pre-fix every proxied WebSocket upgrade —
// incl. /api/v1/audit/ws, the only WS endpoint, reachable solely via the
// gateway — returned 502 "can't switch protocols using non-Hijacker
// ResponseWriter", and proxied SSE streams lost explicit flushing (events
// batched in the 4KB bufio). Same chain family as hijack_chain_r192_test.go
// (#386) and metrics_unwrap_r988_test.go (#988).

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Leg 1: exact production nesting — the inner handler receives
// circuitResponseWriter and must be able to Hijack through it.
func TestCircuitResponseWriter_UnwrapLetsHijackThrough_r991(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	cw := &circuitResponseWriter{ResponseWriter: base, status: 200}

	if _, _, err := (http.NewResponseController(cw)).Hijack(); err != nil {
		t.Fatalf("Hijack must reach the base writer via Unwrap, got: %v", err)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked")
	}
}

// Leg 2: mounted CircuitMiddleware(handler) over a hijackable base writer,
// driven by ServeHTTP directly (no real network).
func TestCircuitMiddleware_StackHijackViaResponseController_r991(t *testing.T) {
	base := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	var hijackErr error
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		hijackErr = err
	})
	registry := NewCircuitRegistry(CircuitConfig{})
	stack := CircuitMiddleware("/api/v1/audit", registry, inner)
	stack.ServeHTTP(base, httptest.NewRequest("GET", "/api/v1/audit/ws", nil))
	if hijackErr != nil {
		t.Fatalf("ResponseController.Hijack through mounted CircuitMiddleware stack: %v", hijackErr)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked through the mounted stack")
	}
}
