package service

// (#s2 F2c, pentest 2026-12-01) regressions: ForceLogout must kill the
// victim's ALREADY-ISSUED access tokens at the gateway. The gateway honors
// only the Redis JTI blocklist + revoked-before watermark (never the
// sessions table), so revoking DB rows + refresh tokens alone left every
// outstanding access token valid until natural exp (verified live: a
// force-logged-out token still answered /me with 200).

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/services/auth/internal/domain"
)

func (e *taTestEnv) withBlocklist(t *testing.T) *ggidauth.JTIBlocklist {
	t.Helper()
	bl := ggidauth.NewJTIBlocklist(e.rdb)
	e.svc.SetJTIBlocklist(bl)
	return bl
}

func seedSessionWithJTI(t *testing.T, e *taTestEnv, userID, sessionID uuid.UUID, jti string, exp time.Time) {
	t.Helper()
	if err := e.sessRepo.Create(context.Background(), &domain.Session{
		ID: sessionID, TenantID: e.tenantID, UserID: userID,
		ExpiresAt: time.Now().Add(time.Hour), JTI: jti, TokenExp: exp,
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
}

// Without an exemption the per-user revoked-before watermark must be set:
// the gateway rejects every token with iat <= watermark.
func TestForceLogout_SetsRevokedBeforeWatermark(t *testing.T) {
	env := newTaTestEnv(t)
	bl := env.withBlocklist(t)
	userID := uuid.New()
	before := time.Now().UTC().Truncate(time.Second)
	seedSessionWithJTI(t, env, userID, uuid.New(), "jti-a", time.Now().Add(10*time.Minute))
	seedSessionWithJTI(t, env, userID, uuid.New(), "jti-b", time.Now().Add(10*time.Minute))

	count, err := env.svc.ForceLogout(context.Background(), env.tenantID, userID, uuid.Nil)
	if err != nil || count != 2 {
		t.Fatalf("ForceLogout = (%d, %v), want (2, nil)", count, err)
	}

	wm, ok, err := bl.RevokedBefore(context.Background(), env.tenantID.String(), userID.String())
	if err != nil || !ok {
		t.Fatalf("revoked-before watermark must be set after force logout (ok=%v err=%v)", ok, err)
	}
	if wm.Before(before) {
		t.Fatalf("watermark %v is older than the logout instant %v - pre-logout tokens would pass CAE", wm, before)
	}
}

// With except_session_id ("log out my other devices") the kept session's
// token must stay valid, so no watermark - the OTHER sessions' jtis must be
// in the blocklist individually.
func TestForceLogout_ExceptSession_RevokesOtherJTIsOnly(t *testing.T) {
	env := newTaTestEnv(t)
	bl := env.withBlocklist(t)
	userID := uuid.New()
	kept := uuid.New()
	other := uuid.New()
	seedSessionWithJTI(t, env, userID, kept, "jti-kept", time.Now().Add(10*time.Minute))
	seedSessionWithJTI(t, env, userID, other, "jti-other", time.Now().Add(10*time.Minute))

	count, err := env.svc.ForceLogout(context.Background(), env.tenantID, userID, kept)
	if err != nil || count != 1 {
		t.Fatalf("ForceLogout = (%d, %v), want (1, nil)", count, err)
	}

	if _, ok, _ := bl.RevokedBefore(context.Background(), env.tenantID.String(), userID.String()); ok {
		t.Fatal("watermark must NOT be set when a session is exempted - it would kill the kept session's token")
	}
	if !bl.IsRevoked(context.Background(), "jti-other") {
		t.Fatal("revoked session's jti must be in the blocklist - its access token still passes CAE")
	}
	if bl.IsRevoked(context.Background(), "jti-kept") {
		t.Fatal("exempted session's jti must NOT be blocklisted")
	}
}

// A blocklist write failure is an incomplete containment and must surface
// as an error (same contract as #205 R80), never as a silent 200.
func TestForceLogout_WatermarkFailureSurfaces(t *testing.T) {
	env := newTaTestEnv(t)
	dead := miniredis.RunT(t)
	deadAddr := dead.Addr()
	dead.Close() // nothing listens -> every command errors
	deadRdb := redis.NewClient(&redis.Options{Addr: deadAddr})
	t.Cleanup(func() { deadRdb.Close() })
	env.svc.SetJTIBlocklist(ggidauth.NewJTIBlocklist(deadRdb))

	userID := uuid.New()
	seedSessionWithJTI(t, env, userID, uuid.New(), "jti-a", time.Now().Add(10*time.Minute))

	if _, err := env.svc.ForceLogout(context.Background(), env.tenantID, userID, uuid.Nil); err == nil {
		t.Fatal("ForceLogout must return an error when the revoked-before watermark cannot be written")
	}
}
