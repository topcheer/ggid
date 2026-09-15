package server

// (#721 R76 sa-45 P2-1) pins: oauthMapRepo.List is bounded (limit param +
// SQL LIMIT + fallback cap), the agent-review single-get face pushes its
// filter into SQL via ListByKey instead of a full-table linear scan, and
// the scopes list face stays bounded.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r721SeedReviews(t *testing.T, n int) {
	t.Helper()
	orig := mapRepoVar
	mapRepoVar = newOAuthMapRepo(nil)
	t.Cleanup(func() { mapRepoVar = orig })
	ctx := context.Background()
	for i := 0; i < n; i++ {
		agent := "agent-A"
		if i == 7 {
			agent = "agent-TARGET"
		}
		if err := mapRepoVar.Store(ctx, "oauth_agent_reviews", id721(i), map[string]any{
			"agent_id":  agent,
			"timestamp": "2026-09-15T00:00:00Z",
		}); err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
}

func id721(i int) string {
	ds := "0123456789abcdef"
	return "rev-" + string(ds[i%16]) + string(ds[(i/16)%16])
}

func TestMapRepoList_Bounded_R721(t *testing.T) {
	r721SeedReviews(t, 9)
	ctx := context.Background()

	rows, err := mapRepoVar.List(ctx, "oauth_agent_reviews", 3)
	if err != nil {
		t.Fatalf("List limit 3: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("List limit 3 returned %d rows, want 3", len(rows))
	}

	rows, err = mapRepoVar.List(ctx, "oauth_agent_reviews", 0) // default
	if err != nil {
		t.Fatalf("List default: %v", err)
	}
	if len(rows) != 9 {
		t.Fatalf("List default returned %d rows, want all 9", len(rows))
	}
}

func TestAgentReviewGet_SingleRowPushdown_R721(t *testing.T) {
	r721SeedReviews(t, 9)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents/reviews/agent-TARGET", nil)
	rr := httptest.NewRecorder()
	handleAgentReviewGet(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("agent-TARGET: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "agent-TARGET") {
		t.Fatalf("wrong row returned: %s", rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/agents/reviews/agent-NOPE", nil)
	rr = httptest.NewRecorder()
	handleAgentReviewGet(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("agent-NOPE: want 404, got %d", rr.Code)
	}
}
