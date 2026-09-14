package httpserver

// (#619 R41) PUT with unknown id must 404 (was: 200 fabricated success via
// 0-row Exec); GET on a failing repo must 500 (was: silent empty 200).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestITDRComposite_PUT_UnknownID_404(t *testing.T) {
	s := &HTTPServer{}
	// memory path: unknown id -> 404 (repo path returns sentinel for 0 rows)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/composite-rules/00000000-0000-0000-0000-000000000000",
		strings.NewReader(`{"name":"x","signals":["login_failure"],"min_signals":1,"window_minutes":5,"severity":"low","actions":[]}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#663 R55) mutations now gated
	rr := httptest.NewRecorder()
	s.handleITDRComposite(rr, req)
	// memory store arm: unknown id 404; ensures no fabricated 200
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown id must 404, got %d", rr.Code)
	}
}

// (#663 R55) ITDR rule mutations now gated like every config face.
func TestITDRComposite_PutGated(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/composite-rules/00000000-0000-0000-0000-000000000000",
		strings.NewReader(`{"name":"x","signals":["s1"],"min_signals":1}`))
	rr := httptest.NewRecorder()
	s.handleITDRComposite(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("ungated ITDR PUT must 403, got %d", rr.Code)
	}
}
