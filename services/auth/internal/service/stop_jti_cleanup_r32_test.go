package service

// (#786 V5 R32) companion: StopJTICleanup used a select-default
// check-then-close that let two concurrent callers double-close. jtiCleanupDone
// is made in init(), so the Once can be exercised directly.

import (
	"sync"
	"testing"
)

func TestStopJTICleanup_ConcurrentSafe(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			StopJTICleanup() // must not panic
		}()
	}
	wg.Wait()
	StopJTICleanup() // sequential follow-up also safe
	select {
	case <-jtiCleanupDone:
	default:
		t.Fatal("jtiCleanupDone not closed after StopJTICleanup")
	}
}
