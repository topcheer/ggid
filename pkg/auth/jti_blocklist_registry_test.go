package auth

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"
)

// Pentest 2026-12-01 (S2-2): the per-session jti registry is what lets a
// logout kill tokens that were ROTATED AWAY during the session (the session
// row only ever carries the current jti). These tests pin the registry
// semantics the auth/oauth services rely on.
func newRegistryTestEnv(t *testing.T) (*JTIBlocklist, *miniredis.Miniredis, *goredis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewJTIBlocklist(rdb), mr, rdb
}

func TestSessionJTIRegistry_TrackAndRevokeAll(t *testing.T) {
	ctx := context.Background()
	bl, mr, _ := newRegistryTestEnv(t)

	sessionID := "11111111-1111-1111-1111-111111111111"
	exp := time.Now().Add(30 * time.Minute)
	for _, jti := range []string{"jti-login", "jti-rot-1", "jti-rot-2"} {
		if err := bl.TrackSessionJTI(ctx, sessionID, jti, exp); err != nil {
			t.Fatalf("TrackSessionJTI(%s): %v", jti, err)
		}
	}

	if !mr.Exists(sessionJTIKeyPrefix + sessionID) {
		t.Fatal("registry key missing after tracking")
	}

	n, err := bl.RevokeSessionJTIs(ctx, sessionID)
	if err != nil {
		t.Fatalf("RevokeSessionJTIs: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 jtis swept, got %d", n)
	}
	for _, jti := range []string{"jti-login", "jti-rot-1", "jti-rot-2"} {
		if !bl.IsRevoked(ctx, jti) {
			t.Fatalf("rotated token %q survives session revocation", jti)
		}
	}
	if mr.Exists(sessionJTIKeyPrefix + sessionID) {
		t.Fatal("registry key should be dropped after the sweep")
	}

	// Idempotent: a second sweep finds nothing and must not error.
	if n, err := bl.RevokeSessionJTIs(ctx, sessionID); err != nil || n != 0 {
		t.Fatalf("second sweep: n=%d err=%v, want 0/nil", n, err)
	}
}

// Expired members are counted but NOT re-added to the blocklist - the token is
// already dead by exp, so polluting the blocklist ZSET would only waste memory.
func TestSessionJTIRegistry_ExpiredMembersNotReblocked(t *testing.T) {
	ctx := context.Background()
	bl, _, _ := newRegistryTestEnv(t)

	sessionID := "22222222-2222-2222-2222-222222222222"
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	if err := bl.TrackSessionJTI(ctx, sessionID, "jti-expired", past); err != nil {
		t.Fatalf("track expired: %v", err)
	}
	if err := bl.TrackSessionJTI(ctx, sessionID, "jti-live", future); err != nil {
		t.Fatalf("track live: %v", err)
	}

	n, err := bl.RevokeSessionJTIs(ctx, sessionID)
	if err != nil {
		t.Fatalf("RevokeSessionJTIs: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 processed, got %d", n)
	}
	if bl.IsRevoked(ctx, "jti-expired") {
		t.Fatal("expired jti must not be re-added to the blocklist")
	}
	if !bl.IsRevoked(ctx, "jti-live") {
		t.Fatal("live rotated jti must be blocklisted")
	}
}

func TestSessionJTIRegistry_NoopGuards(t *testing.T) {
	ctx := context.Background()
	bl, _, _ := newRegistryTestEnv(t)

	// Empty session / jti are silent no-ops (login path must never fail on them).
	if err := bl.TrackSessionJTI(ctx, "", "jti", time.Now()); err != nil {
		t.Fatalf("empty session: %v", err)
	}
	if err := bl.TrackSessionJTI(ctx, "s", "", time.Now()); err != nil {
		t.Fatalf("empty jti: %v", err)
	}
	if n, err := bl.RevokeSessionJTIs(ctx, ""); err != nil || n != 0 {
		t.Fatalf("empty session revoke: n=%d err=%v", n, err)
	}
	// Nil receiver / nil rdb must not panic - the wiring is optional.
	var nilBL *JTIBlocklist
	if err := nilBL.TrackSessionJTI(ctx, "s", "j", time.Now()); err != nil {
		t.Fatalf("nil receiver track: %v", err)
	}
	if n, err := nilBL.RevokeSessionJTIs(ctx, "s"); err != nil || n != 0 {
		t.Fatalf("nil receiver revoke: n=%d err=%v", n, err)
	}
	emptyBL := NewJTIBlocklist(nil)
	if n, err := emptyBL.RevokeSessionJTIs(ctx, "s"); err != nil || n != 0 {
		t.Fatalf("nil rdb revoke: n=%d err=%v", n, err)
	}
}
