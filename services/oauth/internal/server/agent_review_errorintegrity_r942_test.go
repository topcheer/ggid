package server

// (#942 R53) agent-review decision persistence nail: handleAgentReviewUpdate
// used to (a) fold ANY Get error into 404 - a DB outage answered "review not
// found" instead of 5xx - and (b) discard the Store error and answer 200 with
// the "updated" record: an admin deny/exempt decision silently vanished on DB
// failure while the review item stayed pending forever.
//
// mapRepoVar is the oauthMapRepoAPI interface seam (#225 R89), so the legs
// inject failing/succeeding stubs directly - no unreachable-pool hack needed.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type r942Stub struct {
	getErr    error // returned by Get (nil = serve getRow)
	getRow    map[string]any
	storeErr  error          // returned by Store
	stored    map[string]any // last Store payload
	storeHits int
}

func (s *r942Stub) EnsureSchema(ctx context.Context) error { return nil }
func (s *r942Stub) Store(ctx context.Context, table, id string, data map[string]any) error {
	if s.storeErr != nil {
		return s.storeErr
	}
	s.stored = data
	s.storeHits++
	return nil
}
func (s *r942Stub) List(ctx context.Context, table string, limit int) ([]map[string]any, error) {
	return nil, nil
}
func (s *r942Stub) ListByKey(ctx context.Context, table, key, value string, limit int) ([]map[string]any, error) {
	return nil, nil
}
func (s *r942Stub) Get(ctx context.Context, table, id string) (map[string]any, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.getRow, nil
}
func (s *r942Stub) Delete(ctx context.Context, table, id string) error { return nil }

func r942UpdateReq() *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/agents/reviews/rev_1",
		strings.NewReader(`{"decision":"deny","comment":"no"}`))
	req.Header.Set("X-Scopes", "tenant:admin")
	return req
}

func TestAgentReviewUpdate_ErrorIntegrity_R942(t *testing.T) {
	prev := mapRepoVar
	defer func() { mapRepoVar = prev }()

	// Leg 1: genuine miss (errMapNotFound) -> honest 404 (classification
	// preserved; the fix must not blanket-504 every miss).
	mapRepoVar = &r942Stub{getErr: errMapNotFound}
	w := httptest.NewRecorder()
	handleAgentReviewUpdate(w, r942UpdateReq())
	if w.Code != http.StatusNotFound {
		t.Fatalf("genuine miss must 404, got %d", w.Code)
	}

	// Leg 2: infra failure on Get -> 503, NOT 404 (the old code folded DB
	// outages into "review not found").
	mapRepoVar = &r942Stub{getErr: errors.New("connection reset")}
	w = httptest.NewRecorder()
	handleAgentReviewUpdate(w, r942UpdateReq())
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("infra Get failure must 503, got %d", w.Code)
	}

	// Leg 3 (the core silent-loss leg): Get succeeds, Store fails -> 500,
	// never 200. The old contract answered 200 with the deny record echoed
	// while nothing was persisted.
	mapRepoVar = &r942Stub{
		getRow:   map[string]any{"id": "rev_1", "decision": "pending"},
		storeErr: errors.New("insert failed"),
	}
	w = httptest.NewRecorder()
	handleAgentReviewUpdate(w, r942UpdateReq())
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("Store failure must 500, got %d body=%s", w.Code, w.Body.String())
	}

	// Leg 4: happy path -> 200 only after the Store actually persisted the
	// decision (persist-before-200 ordering).
	mapRepoVar = &r942Stub{getRow: map[string]any{"id": "rev_1", "decision": "pending"}}
	w = httptest.NewRecorder()
	handleAgentReviewUpdate(w, r942UpdateReq())
	if w.Code != http.StatusOK {
		t.Fatalf("happy path must 200, got %d body=%s", w.Code, w.Body.String())
	}
	stub := mapRepoVar.(*r942Stub)
	if stub.storeHits != 1 {
		t.Fatalf("decision must be persisted exactly once, got %d", stub.storeHits)
	}
	if stub.stored["decision"] != "deny" {
		t.Fatalf("persisted decision must be deny, got %v", stub.stored["decision"])
	}
}
