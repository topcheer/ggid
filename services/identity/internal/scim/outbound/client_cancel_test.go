package outbound

// (#57 R29) Regression: ctx cancellation during the SCIM retry loop must
// return promptly instead of paying the remaining ctx-unaware backoffs
// (the old bare `break` only exited the select) and must not count the
// cancellation as a circuit-breaker failure.

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClient_Execute_CancelledCtxFailsFast(t *testing.T) {
	client := NewClient(nil)
	// Unreachable loopback port: connection refused is immediate, so the
	// only meaningful delay would come from the retry backoffs.
	client.AddTarget(&Target{
		Name: "dead-target", Endpoint: "http://127.0.0.1:1/scim",
		Enabled: true,
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled: simulates shutdown/disconnect mid-sync

	start := time.Now()
	log, err := client.Execute(ctx, "dead-target", OpCreateUser, GGIDUser{ID: "u1"})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if log.Status != "failed" {
		t.Fatalf("expected status failed, got %s", log.Status)
	}
	// Old behavior paid ~3s of backoff after cancellation; the fix returns
	// immediately. Allow generous slack for CI jitter.
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("cancellation should return promptly, took %v", elapsed)
	}
}
