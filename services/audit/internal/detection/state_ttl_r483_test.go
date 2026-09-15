package detection

// (R483 sa-54 F1) pin: MemStateStore is the PRODUCTION fallback when
// REDIS_URL is unset - the windowTTL parameter used to be silently
// discarded, making every stateful-rule event a permanent entry. Cleanup
// must now be observable: entries and counters outside their window are
// pruned on the next write.

import (
	"context"
	"testing"
	"time"
)

func TestMemStateStore_TTLPrune_R483(t *testing.T) {
	s := NewMemStateStore()
	ctx := context.Background()
	t0 := time.Now().Unix()

	// events older than the 60s window are pruned when a newer one lands
	if err := s.AddEvent(ctx, "k", t0-3600, "old1", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.AddEvent(ctx, "k", t0-3500, "old2", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.AddEvent(ctx, "k", t0, "fresh", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	got, err := s.EventsSince(ctx, "k", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "fresh" {
		t.Fatalf("expired events must be pruned on write, got %v", got)
	}

	// counters expire with their window: a spike older than the window
	// must not carry into a later increment
	if _, err := s.Incr(ctx, "c", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	s.counts["c"] = countEntry{n: 99, ts: time.Now().Unix() - 3600}
	n, err := s.Incr(ctx, "c", 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expired counter must restart at 1, got %d", n)
	}

	// zero TTL keeps the legacy append-only behavior (caller opted out)
	if err := s.AddEvent(ctx, "z", t0-3600, "keep", 0); err != nil {
		t.Fatal(err)
	}
	got, _ = s.EventsSince(ctx, "z", 0)
	if len(got) != 1 {
		t.Fatalf("zero-TTL must not prune, got %v", got)
	}
}
