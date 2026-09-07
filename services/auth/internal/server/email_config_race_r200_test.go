package server

import (
	"context"
	"sync"
	"testing"
	"time"
)

// (#R200, sa-177/sa-178) emailRepo.config is written by the admin PUT while
// async send goroutines read it. The RWMutex + snapshot() must keep the
// read side tear-free; run with -race to prove it (the pre-fix struct was
// -race-instant).
func TestEmailRepoConfigConcurrentPutVsSnapshot(t *testing.T) {
	r := &emailRepo{}
	r.mu.Lock()
	r.config = EmailConfig{Provider: "smtp", Host: "old.example", Port: 25, Username: "u", From: "noreply@example", UseTLS: false, APIKey: "old-key"}
	r.mu.Unlock()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // writer: PUT-shaped config swaps
		defer wg.Done()
		for i := 0; i < 500; i++ {
			r.mu.Lock()
			r.config = EmailConfig{Provider: "smtp", Host: "new.example", Port: 587, Username: "u2", From: "noreply2@example", UseTLS: true, APIKey: "new-key"}
			r.mu.Unlock()
		}
		close(stop)
	}()
	go func() { // reader: SendEmail-entry snapshot shape
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			cfg := r.snapshot()
			_ = cfg.Host + cfg.From // consume the copy
		}
	}()
	wg.Wait()

	// And the SendEmail entry contract: one snapshot stays coherent for a
	// whole send - mid-send PUTs must not change it.
	cfg := r.snapshot()
	r.mu.Lock()
	r.config.Host = "swapped.example"
	r.mu.Unlock()
	if cfg.Host == "swapped.example" {
		t.Fatal("snapshot aliased live config - must be a value copy")
	}
	r.mu.Lock()
	r.config.Host = cfg.Host // restore
	r.mu.Unlock()
	_ = time.Second // keep time imported for future deadline assertions
	_ = context.Background
}
