package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#808 R36) The nil-store paths of the JIT routes used to be dishonest:
//   - handleJITElevate skipped persistence (old `if s.jitRepo != nil` seam)
//     yet still returned 202 pending_approval with a request_id no approval
//     flow could ever find - fabricated acceptance, the same failure family
//     as the GDPR fake 202 that opened #808.
//   - handleJIT dereferences s.jitRepo on every sub-route (pending-dedup
//     List, Create, Approve...) and would panic on a bare HTTPServer.
//
// Both must now fail honestly with 503 before touching the store.
func TestJIT_NilStoreHonest503_R808(t *testing.T) {
	s := &HTTPServer{}

	// Leg-pulse 1: elevation request with a valid payload on a server with
	// no JIT store - must be 503, never a fabricated 202.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/jit/elevate",
		strings.NewReader(`{"requested_role":"admin","duration":"1h","justification":"x"}`))
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	req.Header.Set("X-User-ID", uuid.New().String())
	w := httptest.NewRecorder()
	s.handleJITElevate(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store elevation must be 503, got %d body=%s (#808 R36)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "JIT store not configured") {
		t.Fatalf("expected honest 'JIT store not configured' error, got %s (#808 R36)", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "pending_approval") || strings.Contains(w.Body.String(), "request_id") {
		t.Fatalf("nil-store elevation must not fabricate acceptance, got %s (#808 R36)", w.Body.String())
	}

	// Leg-pulse 2: list requests through handleJIT on the same bare server -
	// must be 503, not a nil-dereference panic.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/policies/jit/requests", nil)
	w2 := httptest.NewRecorder()
	s.handleJIT(w2, req2)
	if w2.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store handleJIT must be 503, got %d body=%s (#808 R36)", w2.Code, w2.Body.String())
	}
}
