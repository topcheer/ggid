package httpserver

// (#561 F5 R33) PUT previously persisted any shape verbatim (negative grace,
// absurd cycles, free-text assignment) and swapped a bare global under
// concurrent GET/PUT (data race).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/service"
)

func r33CfgServer() *HTTPServer { return NewHTTPServer(nil, service.NewPolicyService(nil), nil) }

func TestAccessReviewConfig_PUTValidation(t *testing.T) {
	s := r33CfgServer()
	cases := []struct{ name, body string }{
		{"bad cycle", `{"review_cycle":"whenever","reviewer_assignment":"manager","grace_period_days":30}`},
		{"custom no days", `{"review_cycle":"custom","custom_cycle_days":0,"reviewer_assignment":"manager","grace_period_days":30}`},
		{"custom huge days", `{"review_cycle":"custom","custom_cycle_days":99999,"reviewer_assignment":"manager","grace_period_days":30}`},
		{"bad assignment", `{"review_cycle":"quarterly","reviewer_assignment":"whoever","grace_period_days":30}`},
		{"negative grace", `{"review_cycle":"quarterly","reviewer_assignment":"manager","grace_period_days":-1}`},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/policy/access-review/config", strings.NewReader(c.body))
		s.handleAccessReviewConfig(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s must 400, got %d", c.name, w.Code)
		}
	}
	// valid PUT lands and GET round-trips it
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/policy/access-review/config", strings.NewReader(`{"review_cycle":"monthly","reviewer_assignment":"peer","grace_period_days":7,"scope_filters":["active_only"]}`))
	s.handleAccessReviewConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid PUT must 200, got %d", w.Code)
	}
	g := httptest.NewRecorder()
	s.handleAccessReviewConfig(g, httptest.NewRequest(http.MethodGet, "/api/v1/policy/access-review/config", nil))
	if !strings.Contains(g.Body.String(), `"monthly"`) {
		t.Fatalf("GET must round-trip the stored config, got %s", g.Body.String())
	}
}

func TestAccessReviewConfig_ConcurrentGetPut(t *testing.T) {
	s := r33CfgServer()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			w := httptest.NewRecorder()
			s.handleAccessReviewConfig(w, httptest.NewRequest(http.MethodGet, "/api/v1/policy/access-review/config", nil))
			if w.Code != http.StatusOK {
				t.Errorf("GET failed mid-PUTs: %d", w.Code)
			}
		}
	}()
	for i := 0; i < 50; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/policy/access-review/config", strings.NewReader(`{"review_cycle":"annual","reviewer_assignment":"random","grace_period_days":14}`))
		s.handleAccessReviewConfig(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT %d failed: %d", i, w.Code)
		}
	}
	<-done
}
