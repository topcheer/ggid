package auth

// (#120 R50) Regression: the revocation watermark primitives round-trip and
// expire; absent watermark reports ok=false.

import (
	"context"
	"testing"
	"time"
)

func TestJTIBlocklist_RevokedBeforeWatermark(t *testing.T) {
	bl, mr := newTestBlocklist(t)
	ctx := context.Background()

	if _, ok, err := bl.RevokedBefore(ctx, "t1", "u1"); ok || err != nil {
		t.Fatal("no watermark recorded yet, ok must be false, err nil")
	}

	wm := time.Now().UTC().Truncate(time.Second)
	if err := bl.SetRevokedBefore(ctx, "t1", "u1", wm, time.Hour); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, ok, err := bl.RevokedBefore(ctx, "t1", "u1")
	if !ok || err != nil {
		t.Fatal("watermark must be readable after set")
	}
	if !got.Equal(wm) {
		t.Fatalf("watermark drift: got %v want %v", got, wm)
	}
	// Tenant/user scoping: another user has no watermark.
	if _, ok, _ := bl.RevokedBefore(ctx, "t1", "u2"); ok {
		t.Fatal("watermark leaked across users")
	}
	// TTL expiry: after fast-forward the watermark disappears.
	mr.FastForward(2 * time.Hour)
	if _, ok, _ := bl.RevokedBefore(ctx, "t1", "u1"); ok {
		t.Fatal("watermark must expire with TTL")
	}
}
