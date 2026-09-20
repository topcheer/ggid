package middleware

// (#464 R61) regression pins: the four gateway middleware janitor loops
// (botdetect / coalesce / ratelimit / jti_replay) gained per-tick recover so a
// single panicking sweep no longer kills the cleanup goroutine permanently
// (memory-bloat class #960 / #484 / #464 / #498 canon). The panic path itself
// is not injectable without a production seam (precedent: response_cache /
// tier_ratelimit #464 and posture #960 also shipped unpinned recover); these
// pins instead drive each loop's new tick closure on its normal path and the
// done-exit, locking the loop shape in place.

import (
	"testing"
	"time"
)

func TestBotDetectStoreCleanupLoopSweepsExpired(t *testing.T) {
	b := NewBehavioralBotDetect(10, 2*time.Millisecond) // tick = 4ms
	defer b.StopCleanup()

	now := time.Now()
	b.store.mu.Lock()
	b.store.buckets["stale"] = &botRequestLog{count: 1, expires: now.Add(-time.Second)}
	b.store.buckets["live"] = &botRequestLog{count: 1, expires: now.Add(time.Minute)}
	b.store.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.store.mu.Lock()
		_, staleAlive := b.store.buckets["stale"]
		_, liveAlive := b.store.buckets["live"]
		b.store.mu.Unlock()
		if !staleAlive {
			if !liveAlive {
				t.Fatal("cleanup swept a non-expired bucket (live entry removed)")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("expired botdetect bucket never swept - cleanupLoop not ticking")
}

func TestCoalescerCleanupLoopSweepsExpired(t *testing.T) {
	rc := NewRequestCoalescer(2 * time.Millisecond) // tick = ttl = 2ms
	defer rc.StopCleanup()

	now := time.Now()
	rc.mu.Lock()
	rc.cache["stale"] = &cachedResponse{expires: now.Add(-time.Second)}
	rc.cache["live"] = &cachedResponse{expires: now.Add(time.Minute)}
	rc.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rc.mu.Lock()
		_, staleAlive := rc.cache["stale"]
		_, liveAlive := rc.cache["live"]
		rc.mu.Unlock()
		if !staleAlive {
			if !liveAlive {
				t.Fatal("cleanup swept a non-expired cache entry (live entry removed)")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("expired coalescer cache entry never swept - cleanupLoop not ticking")
}

func TestJTIReplayCleanupLoopSweepsExpired(t *testing.T) {
	tr := NewJTIReplayTracker(4 * time.Millisecond) // tick = maxAge/2 = 2ms
	defer tr.StopCleanup()

	now := time.Now()
	tr.mu.Lock()
	tr.seen["stale"] = now.Add(-time.Second)
	tr.seen["live"] = now.Add(time.Minute)
	tr.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tr.mu.Lock()
		_, staleAlive := tr.seen["stale"]
		_, liveAlive := tr.seen["live"]
		tr.mu.Unlock()
		if !staleAlive {
			if !liveAlive {
				t.Fatal("cleanup swept a non-expired jti (live entry removed)")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("expired jti never swept - cleanupLoop not ticking")
}

func TestRateLimiterCleanupExitsOnDone(t *testing.T) {
	// 5-minute hardcoded tick: only the done-exit path is observable in test
	// time. The constructor starts one cleanup goroutine; drive a second one
	// directly to assert it honors StopCleanup.
	rl := NewRateLimiter(RateLimitConfig{LoginLimit: 5, APILimit: 100, Window: time.Minute})
	exited := make(chan struct{})
	go func() {
		rl.cleanup()
		close(exited)
	}()
	rl.StopCleanup()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("rate limiter cleanup goroutine did not exit after StopCleanup")
	}
}
