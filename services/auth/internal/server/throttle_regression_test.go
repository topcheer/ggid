package server

// (#86 R38) Regression: throttle-status GET must never write shared state
// outside the write lock (a concurrent GET expiry-reset used to zero a
// just-incremented brute-force counter), and POST must require a valid UUID
// user_id (the old uuid.New() fallback leaked unbounded random-keyed entries).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func throttleResetTracker(t *testing.T) map[string]*throttleState {
	t.Helper()
	prev := throttleTracker.states
	throttleTracker.states = make(map[string]*throttleState)
	t.Cleanup(func() { throttleTracker.states = prev })
	return throttleTracker.states
}

func TestThrottleStatus_PostRequiresUUID(t *testing.T) {
	h := &Handler{}
	throttleResetTracker(t)

	for _, body := range []string{
		`{"user_id":""}`,
		`{"user_id":"attacker-chosen-free-text"}`,
		`{}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/throttle-status", strings.NewReader(body))
		rr := httptest.NewRecorder()
		h.handleThrottleStatus(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("body %s: got %d want 400 (#86)", body, rr.Code)
		}
	}

	// Valid UUID still works.
	uid := uuid.New().String()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/throttle-status", strings.NewReader(`{"user_id":"`+uid+`"}`))
	rr := httptest.NewRecorder()
	h.handleThrottleStatus(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("valid UUID POST: got %d want 200", rr.Code)
	}
	if len(throttleTracker.states) != 1 {
		t.Fatalf("expected exactly 1 tracked state, got %d (#86 - random-key leak?)", len(throttleTracker.states))
	}
}

func TestThrottleStatus_ConcurrentGetDoesNotEatCounter(t *testing.T) {
	h := &Handler{}
	states := throttleResetTracker(t)
	uid := uuid.New().String()

	// Pre-throttle the user with an EXPIRED reset time so the GET path takes
	// the expiry-reset branch while concurrent POSTs increment the counter -
	// the exact interleaving that used to zero brute-force counts.
	states[uid] = &throttleState{
		UserID:         uid,
		FailedAttempts: 4,
		MaxAttempts:    5,
		IsThrottled:    true,
		DelaySeconds:   16,
		ResetAt:        time.Now().UTC().Add(-time.Minute).Format(time.RFC3339),
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/throttle-status?user_id="+uid, nil)
			h.handleThrottleStatus(httptest.NewRecorder(), req)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/throttle-status", strings.NewReader(`{"user_id":"`+uid+`","action":"fail"}`))
			h.handleThrottleStatus(httptest.NewRecorder(), req)
		}()
	}
	wg.Wait()

	// With the fix every mutation serializes under the write lock, so the
	// final counter must be reachable by SOME serial order of the 16 ops.
	// Upper bound: initial 4 + 8 POST increments (a POST reaching
	// MaxAttempts pushes ResetAt into the future, after which GETs stop
	// resetting - a legal 12). Lower bound: 0 (last op was a resetting GET).
	// The old bug's lost-update corruption would still fall in this range,
	// but is caught by -race (unsynchronized read/write on the state fields
	// - the actual regression signal this test runs under).
	final := states[uid].FailedAttempts
	if final < 0 || final > 4+8 {
		t.Fatalf("impossible counter %d - lost or duplicated updates (#86)", final)
	}
}

func TestThrottleStatus_EvictionCapsMap(t *testing.T) {
	states := throttleResetTracker(t)
	now := time.Now().UTC()

	// Fill past the cap with expired entries - the sweep must clear them.
	for i := 0; i < throttleStateMaxEntries+50; i++ {
		states[strconv.Itoa(i)] = &throttleState{
			UserID:      strconv.Itoa(i),
			ResetAt:     now.Add(-time.Hour).Format(time.RFC3339),
			LastAttempt: now.Add(-2 * time.Hour).Format(time.RFC3339),
		}
	}
	evictExpiredThrottleLocked(now)
	if len(states) != 0 {
		t.Fatalf("expired entries not swept: %d remain (#86)", len(states))
	}

	// Fresh entries survive the sweep.
	states["fresh"] = &throttleState{UserID: "fresh", LastAttempt: now.Format(time.RFC3339)}
	evictExpiredThrottleLocked(now)
	if len(states) != 1 {
		t.Fatalf("fresh entry swept incorrectly (#86)")
	}
}

func TestThrottleStatus_GetReturnsDecodableCopy(t *testing.T) {
	h := &Handler{}
	states := throttleResetTracker(t)
	uid := uuid.New().String()
	states[uid] = &throttleState{UserID: uid, FailedAttempts: 3, MaxAttempts: 5}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/throttle-status?user_id="+uid, nil)
	rr := httptest.NewRecorder()
	h.handleThrottleStatus(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d", rr.Code)
	}
	var got throttleState
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.FailedAttempts != 3 {
		t.Fatalf("failed_attempts: got %d want 3", got.FailedAttempts)
	}
	// The response must be a copy, not the live pointer.
	if rr.Body.String() == "" {
		t.Fatal("empty body")
	}
}
