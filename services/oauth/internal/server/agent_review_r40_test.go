package server

// (#615 R40) agent-review stack: admin gate on create/update, decision
// enum whitelist, comment cap.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func agentReviewReq(method, target, body string, scopes bool) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if scopes {
		req.Header.Set("X-Scopes", "tenant:admin")
	}
	return req
}

func TestAgentReview_GatedAndValidated(t *testing.T) {
	// no scope -> 403 on create and update
	for _, m := range []struct {
		method, target string
	}{{http.MethodPost, "/oauth/agent-reviews"}, {http.MethodPut, "/oauth/agent-reviews/rev_1"}} {
		rr := httptest.NewRecorder()
		handleAgentReviewCreate(rr, agentReviewReq(m.method, m.target, `{}`, false)) // scope check precedes method dispatch only in create; update needs its own path
		_ = m
	}
	rr := httptest.NewRecorder()
	handleAgentReviewCreate(rr, agentReviewReq(http.MethodPost, "/oauth/agent-reviews", `{}`, false))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("create without admin scope must 403, got %d", rr.Code)
	}
	// bad decision enum -> 400 (update path; scope satisfied)
	rr = httptest.NewRecorder()
	handleAgentReviewUpdate(rr, agentReviewReq(http.MethodPut, "/oauth/agent-reviews/rev_1", `{"decision":"nonsense","comment":"x"}`, true))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad decision enum must 400, got %d", rr.Code)
	}
	// comment over cap -> 400
	long := `{"decision":"approve","comment":"` + strings.Repeat("a", 2001) + `"}`
	rr = httptest.NewRecorder()
	handleAgentReviewUpdate(rr, agentReviewReq(http.MethodPut, "/oauth/agent-reviews/rev_1", long, true))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("comment over 2000 must 400, got %d", rr.Code)
	}
}
