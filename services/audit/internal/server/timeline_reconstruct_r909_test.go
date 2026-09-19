package httpserver

// (#909 R42) Regression: timeline reconstruction previously returned the
// same fabricated 2025-01-15 script for ANY input. The real rebuild needs a
// fail-closed tenant header and validates user/time inputs; session-scoped
// reconstruction answers honest 501 instead of silently ignoring the filter.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func timelineReq(body string, hdr map[string]string) (*httptest.ResponseRecorder, *http.Request) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/timeline/reconstruct", strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return httptest.NewRecorder(), req
}

func TestTimelineReconstruct_FailClosedTenant_R909(t *testing.T) {
	s := &HTTPServer{svc: nil}
	w, req := timelineReq(`{"user_id":"00000000-0000-0000-0000-000000000001"}`, nil)
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("no X-Tenant-ID: expected 403, got %d", w.Code)
	}

	w, req = timelineReq(`{}`, map[string]string{"X-Tenant-ID": "not-a-uuid"})
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("malformed tenant: expected 403, got %d", w.Code)
	}
}

func TestTimelineReconstruct_SessionScope_Honest501_R909(t *testing.T) {
	s := &HTTPServer{svc: nil}
	w, req := timelineReq(`{"session_id":"sess-1"}`, map[string]string{"X-Tenant-ID": "00000000-0000-0000-0000-000000000009"})
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("session_id filter: expected honest 501, got %d", w.Code)
	}
}

func TestTimelineReconstruct_InputValidation_R909(t *testing.T) {
	s := &HTTPServer{svc: nil}
	tenant := map[string]string{"X-Tenant-ID": "00000000-0000-0000-0000-000000000009"}

	w, req := timelineReq(`{"user_id":"not-a-uuid"}`, tenant)
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad user_id: expected 400, got %d", w.Code)
	}

	w, req = timelineReq(`{"start_time":"2025-13-99"}`, tenant)
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad start_time: expected 400, got %d", w.Code)
	}
}
