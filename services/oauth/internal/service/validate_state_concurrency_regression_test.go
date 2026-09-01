package service

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// (#175 R70) Regression: ValidateState's in-memory fallback used
// Load -> expiry-check -> Delete - a TOCTOU where two concurrent replays
// both Loaded before either Deleted, consuming the same anti-CSRF state
// twice (RFC 6749 10.12 one-time-use). LoadAndDelete is atomic: exactly
// ONE of N concurrent replays may succeed.
func TestValidateState_ConcurrentReplayExactlyOnce(t *testing.T) {
	svc := &OAuthService{}
	clientID := "test-client-concurrent"
	state := "state-concurrent-replay"

	stateStore.Store(fmt.Sprintf("oauth:state:%s:%s", clientID, state), time.Now().Add(10*time.Minute))

	const n = 32
	var successes int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if svc.ValidateState(clientID, state) {
				atomic.AddInt32(&successes, 1)
			}
		}()
	}
	wg.Wait()
	if successes != 1 {
		t.Fatalf("state must be consumed exactly once under concurrent replay: got %d successes, want 1", successes)
	}
}
