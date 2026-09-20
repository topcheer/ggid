package server

import (
	"testing"
)

// (#sa-49 R44, #498 R286 pattern) A single panicking sweep must not kill the
// CAE scanner loop: per-iteration recover keeps continuous access
// evaluation alive and counts the panic for ops.
func TestCAESweepTick_PanicDoesNotKillLoop(t *testing.T) {
	before := caePanicsTotal.Load()
	for i := 0; i < 3; i++ {
		caeSweepTick(func() { panic("sweep boom") })
	}
	if got := caePanicsTotal.Load() - before; got != 3 {
		t.Fatalf("3 panicking ticks must be recovered and counted, got %d", got)
	}
	// A clean sweep runs without touching the panic counter.
	ran := false
	caeSweepTick(func() { ran = true })
	if !ran {
		t.Fatal("clean sweep must execute")
	}
	if caePanicsTotal.Load()-before != 3 {
		t.Fatal("clean sweep must not increment the panic counter")
	}
}

// (#949 R55) runCAESweep now returns (evaluated, denied) so the manual sweep
// endpoint can report the same real counts the cron logs; a nil pool is the
// documented zero-count early return.
func TestRunCAESweep_NilPoolReturnsZeroCounts_R949(t *testing.T) {
	h := &Handler{}
	evaluated, denied := h.runCAESweep(nil, nil)
	if evaluated != 0 || denied != 0 {
		t.Fatalf("nil pool sweep must return (0,0), got (%d,%d)", evaluated, denied)
	}
}
