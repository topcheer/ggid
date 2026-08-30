package webhook

// (#58 R29) Regression: a cancelled delivery context must fail fast with
// status "failed" (persisted via WithoutCancel when a pool exists) instead
// of continuing to pay retry backoffs. Nil-pool engine: the persist call is
// a no-op, so this pins the fast-fail + status contract.

import (
	"context"
	"testing"
	"time"
)

func TestSend_CancelledCtxFailsFastAsFailed(t *testing.T) {
	engine := NewEngine(nil)
	engine.CreateEndpoint(&Endpoint{
		URL: "http://127.0.0.1:1/hook", Events: []string{"test.cancel"},
		Enabled: true, MaxRetries: 4,
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled: shutdown mid-delivery

	start := time.Now()
	deliveries := engine.Send(ctx, "test.cancel", map[string]any{"k": "v"})
	elapsed := time.Since(start)

	if len(deliveries) != 1 {
		t.Fatalf("expected 1 delivery, got %d", len(deliveries))
	}
	d := deliveries[0]
	if d.Status != "failed" {
		t.Fatalf("expected failed on cancelled ctx, got %s", d.Status)
	}
	// MaxRetries=4 would pay 1+2+4+8s of backoff if cancellation were
	// ignored; the fix must return immediately.
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("cancellation should return promptly, took %v", elapsed)
	}
}
