package middleware

import (
	"sync"
	"testing"
	"time"
)

// closed reports whether ch is closed (non-blocking probe).
func closed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// (#783 D1 R32) Shutdown must be idempotent: the bare close(e.done) was the
// only unguarded lifecycle method among nine gateway middleware - a second
// Shutdown panicked. Pin the guard.
func TestTraceExporter_ShutdownIdempotent(t *testing.T) {
	e := NewTraceExporter(DefaultTracingConfig())
	e.Shutdown()
	if !closed(e.done) {
		t.Fatalf("done channel not closed after first Shutdown")
	}
	e.Shutdown() // must not panic
	if !closed(e.done) {
		t.Fatalf("done channel state changed by second Shutdown")
	}
}

// (#783 D2 R32) Concurrent Stops must not double-close: the select-default
// check-then-act let two racing Stops both take the default branch and
// double-closed. Pin the Once guard with a burst of concurrent Stops plus
// the sequential follow-up.
func TestWSKeepalive_ConcurrentStop(t *testing.T) {
	k := NewWSKeepalive(time.Hour, 10*time.Millisecond)
	k.Start(func() {})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k.Stop()
		}()
	}
	wg.Wait()
	k.Stop() // sequential follow-up must also be safe
	if !closed(k.stop) {
		t.Fatalf("stop channel not closed after Stop")
	}
}
