package service

import (
	"testing"
	"time"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/google/uuid"
)

// Pentest 2026-12-01 (S2-2 live retest root cause): logout only blocklisted
// the jti persisted on the session row, so access tokens that had been
// rotated away earlier in the same session stayed valid until exp. The
// per-session registry sweep (blocklistSessionJTIs) closes that gap.
func TestLogoutByJTI_SweepsRotatedSessionJTIs(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	userID := uuid.New()
	current := "jti-current-1"
	rotated := []string{"jti-rotated-a", "jti-rotated-b"}
	sess := seedSessionWithRefresh(env, env.tenantID, userID, current)

	// Simulate the registry state after two refresh rotations: every jti the
	// session ever minted is tracked, only the last one is on the session row.
	exp := time.Now().Add(time.Hour)
	for _, j := range append([]string{current}, rotated...) {
		if err := bl.TrackSessionJTI(env.ctx(), sess.ID.String(), j, exp); err != nil {
			t.Fatalf("TrackSessionJTI(%s): %v", j, err)
		}
	}

	if err := env.svc.LogoutByJTI(env.ctx(), current, userID, env.tenantID, exp); err != nil {
		t.Fatalf("LogoutByJTI: %v", err)
	}

	for _, j := range rotated {
		if !bl.IsRevoked(env.ctx(), j) {
			t.Fatalf("rotated-away token %q survives logout - live retest B-3 regression", j)
		}
	}
	if !bl.IsRevoked(env.ctx(), current) {
		t.Fatal("current jti not blocklisted after logout")
	}
}

// Same guarantee for the password-change / force-logout path: it lists active
// sessions per user and must sweep each session's registry, not just the
// current jti.
func TestForceLogout_SweepsRotatedSessionJTIs(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	userID := uuid.New()
	current := "jti-force-current"
	rotated := "jti-force-rotated"
	sess := seedSessionWithRefresh(env, env.tenantID, userID, current)

	exp := time.Now().Add(time.Hour)
	for _, j := range []string{current, rotated} {
		if err := bl.TrackSessionJTI(env.ctx(), sess.ID.String(), j, exp); err != nil {
			t.Fatalf("TrackSessionJTI(%s): %v", j, err)
		}
	}

	// Mode A - full force logout (no exemption): the per-user revoked-before
	// watermark is what kills rotated tokens at the gateway (any iat <= now).
	if _, err := env.svc.ForceLogout(env.ctx(), env.tenantID, userID, uuid.Nil); err != nil {
		t.Fatalf("ForceLogout: %v", err)
	}
	if sess.RevokedAt == nil {
		t.Fatal("session not revoked by force logout")
	}
	wm, ok, err := bl.RevokedBefore(env.ctx(), env.tenantID.String(), userID.String())
	if err != nil || !ok {
		t.Fatalf("revoked-before watermark missing after full force logout (ok=%v err=%v)", ok, err)
	}
	if !wm.After(time.Now().Add(-time.Minute)) {
		t.Fatalf("watermark %v is stale, rotated tokens issued after it would survive", wm)
	}

	// Mode B - "log out my other devices" (exempt session): no watermark, so
	// the OTHER sessions' registries must be swept explicitly.
	env2 := newTaTestEnv(t)
	bl2 := ggidauth.NewJTIBlocklist(env2.rdb)
	env2.svc.SetJTIBlocklist(bl2)
	other := seedSessionWithRefresh(env2, env2.tenantID, userID, "jti-other-current")
	kept := seedSessionWithRefresh(env2, env2.tenantID, userID, "jti-kept-current")
	for _, j := range []string{"jti-other-current", "jti-other-rotated"} {
		if err := bl2.TrackSessionJTI(env2.ctx(), other.ID.String(), j, exp); err != nil {
			t.Fatalf("TrackSessionJTI(%s): %v", j, err)
		}
	}
	if err := bl2.TrackSessionJTI(env2.ctx(), kept.ID.String(), "jti-kept-rotated", exp); err != nil {
		t.Fatalf("track kept: %v", err)
	}
	if _, err := env2.svc.ForceLogout(env2.ctx(), env2.tenantID, userID, kept.ID); err != nil {
		t.Fatalf("ForceLogout(except kept): %v", err)
	}
	if !bl2.IsRevoked(env2.ctx(), "jti-other-rotated") {
		t.Fatal("rotated-away token of an OTHER session survives 'logout other devices'")
	}
	if bl2.IsRevoked(env2.ctx(), "jti-kept-rotated") {
		t.Fatal("kept session's rotated token must survive 'logout other devices'")
	}
	if _, ok, _ := bl2.RevokedBefore(env2.ctx(), env2.tenantID.String(), userID.String()); ok {
		t.Fatal("exempt mode must not set the per-user watermark (would kill the kept session)")
	}
}
