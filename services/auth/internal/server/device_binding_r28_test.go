package server

// (#584 R28 sa-55) loadBinding expiry used Delete+Add(-1) unconditionally:
// two concurrent hits on the SAME expired jti decremented the admission
// counter twice for one real removal. Monotone drift permanently defeated
// the capacity gate. Pin: concurrent expiry of one jti decrements exactly
// once (counter ends at actual entry count).

import (
	"sync"
	"testing"
	"time"
)

func TestDeviceBinding_ExpiryDecrementsExactlyOnce(t *testing.T) {
	const jti = "expired-jti-584"
	// Seed one EXPIRED binding (BoundAt far past TTL) + one live sibling
	// so the cache holds exactly 2 real entries.
	bindingCache.Store(jti, &DeviceBinding{TokenJTI: jti, BoundAt: time.Now().Add(-2 * bindingTTL)})
	bindingCache.Store("live-jti-584", &DeviceBinding{TokenJTI: "live-jti-584", BoundAt: time.Now()})
	bindingCacheLen.Store(2)
	t.Cleanup(func() {
		bindingCache.Delete("live-jti-584")
		bindingCacheLen.Store(0)
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			loadBinding(jti) // all 16 race the same expired entry
		}()
	}
	wg.Wait()

	got := bindingCacheLen.Load()
	if got != 1 {
		t.Fatalf("after single real removal counter must be 1 (live sibling), got %d - double-decrement regression", got)
	}
	if _, ok := bindingCache.Load(jti); ok {
		t.Fatal("expired jti must be gone")
	}
}

func TestDeviceBinding_ExpiredEntryMisses(t *testing.T) {
	bindingCache.Store("exp-miss-584", &DeviceBinding{TokenJTI: "exp-miss-584", BoundAt: time.Now().Add(-2 * bindingTTL)})
	bindingCacheLen.Store(1)
	t.Cleanup(func() { bindingCacheLen.Store(0) })

	if _, ok := loadBinding("exp-miss-584"); ok {
		t.Fatal("expired binding must not resolve")
	}
}
