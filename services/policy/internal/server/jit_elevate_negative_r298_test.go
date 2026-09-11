package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#513 R298) negative elevation durations passed all three gates
// (!=0, !>8h, parse ok) and reached the approve side - which does not
// revalidate (jit_handler.go:225 computes from stored DurationMin) - as an
// already-expired ACTIVE grant. Mirror of the request-path clamp at
// jit_handler.go:99. Direct handler call: the pre-gates (method, tenant
// header, user header, JSON decode, requested_role) are satisfiable with
// plain headers on an empty HTTPServer and the negative gate fires BEFORE
// any repo access.
func TestJITElevate_NegativeDurationRejected_R298(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/jit/elevate",
		strings.NewReader(`{"requested_role":"admin","duration":"-1h","justification":"x"}`))
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	req.Header.Set("X-User-ID", uuid.New().String())
	w := httptest.NewRecorder()
	s.handleJITElevate(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("negative duration must be rejected 400, got %d body=%s (#513 R298)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "duration must be positive") {
		t.Fatalf("expected 'duration must be positive' error, got %s (#513 R298)", w.Body.String())
	}
}
