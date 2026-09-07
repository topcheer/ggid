package router

import (
	"sync"
	"testing"
)

// (#394 residue R204) the trust list must be hot-reloadable AND race-free:
// Directors read it on request goroutines while reload swaps it, so the
// field is an atomic.Pointer (bare slice-header swap = data race).
func TestTrustedProxiesAtomicSwap(t *testing.T) {
	var gw Gateway
	if got := gw.loadTrustedProxies(); got != nil {
		t.Fatalf("zero Gateway must load nil trust list, got %v", got)
	}
	gw.trustedProxies.Store(atomicPointerTo(parseTrustedProxies([]string{"10.0.0.0/8"})))
	if got := gw.loadTrustedProxies(); got == nil || got[0].String() != "10.0.0.0/8" {
		t.Fatalf("stored list must round-trip, got %v", got)
	}

	// Hammer swap vs load (-race verifies the atomic contract).
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			gw.trustedProxies.Store(atomicPointerTo(parseTrustedProxies([]string{"192.168.0.0/16"})))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			_ = gw.loadTrustedProxies()
		}
	}()
	wg.Wait()
}
