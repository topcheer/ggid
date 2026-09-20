package middleware

// (#991 R70) pin: responseWriter/panicWriter must expose Unwrap so the
// Hijack chain can traverse the shared service chain (RequestID(PanicRecovery(
// ...)) is mounted by 6 services). coder/websocket's hijacker() walks the
// Unwrap chain (case http.Hijacker / case rwUnwrapper) — pre-fix,
// websocket.Accept under the production chain failed with "http.ResponseWriter
// does not implement http.Hijacker". http.ResponseController uses the same
// walk, so driving it through panicWriter proves both consumers.

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

type hijackableBase struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackableBase) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

// Leg 1: exact production nesting panicWriter{responseWriter{base}}.
func TestPanicWriter_UnwrapLetsHijackThrough_r991(t *testing.T) {
	base := &hijackableBase{ResponseRecorder: httptest.NewRecorder()}
	rw := &panicWriter{responseWriter: &responseWriter{ResponseWriter: base}}

	if _, _, err := (http.NewResponseController(rw)).Hijack(); err != nil {
		t.Fatalf("Hijack must reach the base writer via Unwrap, got: %v", err)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked")
	}
}

// Leg 2: mounted PanicRecovery(handler) — inner handler hijacks through the
// wrapped writer, then a panic mid-upgrade must not crash the stack.
func TestPanicRecovery_StackHijackViaResponseController_r991(t *testing.T) {
	base := &hijackableBase{ResponseRecorder: httptest.NewRecorder()}
	var hijackErr error
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		hijackErr = err
	})
	stack := PanicRecovery(inner)
	stack.ServeHTTP(base, httptest.NewRequest("GET", "/api/v1/audit/ws", nil))
	if hijackErr != nil {
		t.Fatalf("ResponseController.Hijack through mounted PanicRecovery stack: %v", hijackErr)
	}
	if !base.hijacked {
		t.Fatal("base Hijacker was not invoked through the mounted stack")
	}
}
