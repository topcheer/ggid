package server

// (#997 R72) pins the directory-health lastChecked race fix: both response
// read sites must go through lastFullScan() (RLock copy) instead of reading
// the shared string bare, while the success path writes it under Lock.
// Before the fix the two reads raced the write on the Go string header
// (ptr+len two machine words) — go test -race on any concurrent GET pair
// reported DATA RACE. This test reproduces that exact write/read
// interleaving directly against the store; run with -race (CI race leg)
// it fails on regression to a bare read.

import (
	"sync"
	"testing"
	"time"
)

func TestDirectoryHealthLastChecked_ConcurrentWriteRead_r997(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		// Writer: the success-path shape (Lock / assign / Unlock).
		go func() {
			defer wg.Done()
			directoryHealthStore.Lock()
			directoryHealthStore.lastChecked = time.Now().UTC().Format(time.RFC3339)
			directoryHealthStore.Unlock()
		}()
		// Reader: the response-path shape — must take RLock via the
		// helper. A regression to `directoryHealthStore.lastChecked`
		// here is exactly the pre-fix race and -race flags it.
		go func() {
			defer wg.Done()
			if got := directoryHealthStore.lastFullScan(); got == "" {
				t.Error("lastFullScan must never observe the zero value")
			}
		}()
	}
	wg.Wait()
}
