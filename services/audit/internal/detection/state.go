package detection

import (
	"context"
	"sync"
	"time"
)

// MemStateStore is an in-memory StateStore for testing, dev, and the
// no-Redis production fallback.
// (R483 sa-54 F1) the TTL parameter used to be silently discarded: entries
// were append-only and counters never cleaned, so a no-Redis deployment
// grew memory without bound (attacker-controllable: one IP hammering
// failed logins appended one permanent entry each). Cleanup is now lazy
// on write/read: expired entries are pruned under the same lock.
type MemStateStore struct {
	mu     sync.RWMutex
	data   map[string][]stateEntry
	counts map[string]countEntry
}

type stateEntry struct {
	ts     int64
	member string
}

type countEntry struct {
	n  int64
	ts int64 // last increment time, drives expiry
}

// NewMemStateStore creates an in-memory state store.
func NewMemStateStore() *MemStateStore {
	return &MemStateStore{
		data:   make(map[string][]stateEntry),
		counts: make(map[string]countEntry),
	}
}

func (s *MemStateStore) AddEvent(_ context.Context, key string, ts int64, member string, windowTTL time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Lazy cleanup: drop entries older than the window TTL before
	// appending, so a key that stops receiving events still gets pruned
	// the next time it is written, and memory stays proportional to the
	// live window instead of the lifetime event count.
	if windowTTL > 0 {
		// ts is Unix seconds; windowTTL is a time.Duration (nanoseconds).
		cutoff := ts - int64(windowTTL/time.Second)
		kept := s.data[key][:0]
		for _, e := range s.data[key] {
			if e.ts >= cutoff {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			delete(s.data, key)
		} else {
			s.data[key] = kept
		}
	}
	s.data[key] = append(s.data[key], stateEntry{ts: ts, member: member})
	return nil
}

func (s *MemStateStore) EventsSince(_ context.Context, key string, since int64) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result []string
	for _, e := range s.data[key] {
		if e.ts >= since {
			result = append(result, e.member)
		}
	}
	return result, nil
}

func (s *MemStateStore) Incr(_ context.Context, key string, windowTTL time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	// (R483) counters must expire with their window too - a one-off spike
	// used to pin a count entry (and its key) forever.
	if windowTTL > 0 {
		if c, ok := s.counts[key]; ok && now-c.ts >= int64(windowTTL/time.Second) {
			delete(s.counts, key)
		}
	}
	c := s.counts[key]
	c.n++
	c.ts = now
	s.counts[key] = c
	return c.n, nil
}
