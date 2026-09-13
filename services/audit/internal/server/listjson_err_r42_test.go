package httpserver

// (#621 R42) ListJSONTenant error propagation: happy path must survive the
// new error check - nil-pool repo (dev/no-DB mode) returns empty,nil and the
// DELETE arm must still reach its honest 404, never a spurious 500.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListJSONErr_NilPoolHappyPath_Not500(t *testing.T) {
	s := &HTTPServer{memMapRepo2: nil}
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/audit/events/subscribe/00000000-0000-0000-0000-000000000000", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.handleEventSubscription(rr, req)
	if rr.Code == http.StatusInternalServerError {
		t.Fatalf("nil-pool (empty,nil) must not produce 500, got %d", rr.Code)
	}
}
