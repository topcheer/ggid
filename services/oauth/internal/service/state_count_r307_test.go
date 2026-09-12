package service

import (
	"testing"
	"time"
)

// (#529 C1 R307) the stateStore size must be maintained as an atomic
// counter at the mutation sites instead of the per-request O(n) Range
// count (TOCTOU overshoot + 100k-iteration scan near cap). Consuming a
// state via ValidateState must decrement the counter so the cap stays
// truthful as entries expire/consume.
func TestStateCount_MaintainedOnConsume_R307(t *testing.T) {
	// Reset package state for an isolated run.
	stateStore.Range(func(k, _ any) bool { stateStore.Delete(k); return true })
	stateCount.Store(0)

	stateKey := "oauth:state:test-client:test-state"
	stateStore.Store(stateKey, time.Now().Add(time.Minute))
	stateCount.Store(1)

	s := &OAuthService{}
	if !s.ValidateState("test-client", "test-state") {
		t.Fatal("stored state must validate (consumed)")
	}
	if got := stateCount.Load(); got != 0 {
		t.Fatalf("counter must drop to 0 after LoadAndDelete consume, got %d (#529 C1 R307)", got)
	}
	// Replay must fail and not push the counter negative.
	if s.ValidateState("test-client", "test-state") {
		t.Fatal("replayed state must fail")
	}
	if got := stateCount.Load(); got != 0 {
		t.Fatalf("failed replay must not decrement again, got %d (#529 C1 R307)", got)
	}
}
