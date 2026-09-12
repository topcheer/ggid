package middleware

import (
	"errors"
	"sync"
	"testing"
)

// (#547 R315) dropped became atomic - pin the counting semantics under
// concurrency: nil-conn no-ops and failed publishes both count, DroppedCount
// reads race-free (run with -race).
func TestNATSAuditPublisher_DroppedAtomic_R315(t *testing.T) {
	p := NewNATSAuditPublisher(nil, "audit")
	ev := &AuditEvent{Method: "GET"}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.Publish(ev) // nil conn -> no-op, counts as dropped
		}()
	}
	wg.Wait()
	if got := p.DroppedCount(); got != 100 {
		t.Fatalf("nil-conn drops must count, got %d want 100 (#547 R315)", got)
	}

	failing := NewNATSAuditPublisher(errConn{}, "audit")
	if err := failing.Publish(ev); err == nil {
		t.Fatalf("publish error must propagate (#547 R315)")
	}
	if got := failing.DroppedCount(); got != 1 {
		t.Fatalf("failed publish must count, got %d (#547 R315)", got)
	}
}

type errConn struct{}

func (errConn) Publish(string, []byte) error { return errors.New("nats down") }
