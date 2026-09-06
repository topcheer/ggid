package middleware

// (#352 R165) regression: Cleanup must not read bucket.lastRefill without
// the bucket's own lock. The old site read it under the limiter mutex only -
// a data race on a multi-word time.Time. This test exercises the exact
// interleaving the sequential Cleanup test never did: concurrent Allow
// hammering while Cleanup loops; run with -race it fails on the old code.

import (
	"sync"
	"testing"
	"time"
)

func TestTokenBucket_CleanupConcurrentWithAllow(t *testing.T) {
	const key = "race-tenant:203.0.113.9"
	tbl := NewTenantBucketLimiter(nil)
	tbl.getBucket(key, "default", nil)

	var wg sync.WaitGroup
	stop := time.Now().Add(150 * time.Millisecond)

	// Request-goroutine stand-ins hammer Allow (writes lastRefill). Each
	// iteration resolves the bucket through the map (RLock-synchronized)
	// so no test-owned variable is shared unsynchronized.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(stop) {
				tbl.getBucket(key, "default", nil).Allow()
			}
		}()
	}
	// Cleanup goroutine sweeps (reads lastRefill for every bucket).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for time.Now().Before(stop) {
			// maxAge 0 => every read compares against now, maximizing
			// overlap between the read and the concurrent writes.
			tbl.Cleanup(0)
			tbl.getBucket(key, "default", nil)
		}
	}()

	wg.Wait() // -race flags any unsynchronized read/write pair here
}
