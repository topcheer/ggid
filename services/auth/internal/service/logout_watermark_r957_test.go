package service

// (#957 R58) The logout family enforced only the DB side: the gateway (the
// sole per-request access-token enforcement point) honors the JTI blocklist
// + revoked-before watermark and never queries the sessions table. Two legs:
//  1. LogoutAll must write the per-user revoked-before watermark (mirrors
//     RevokeUser step 3b / #120 R50) — otherwise every outstanding access
//     token survives "logout all devices" until natural exp.
//  2. Logout with an untracked session (grant_password fail-open INSERT:
//     jti never persisted) must fall back to the watermark instead of
//     leaving the token family immune to logout.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestLogoutAllWritesWatermark_r957(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	t.Cleanup(bl.Stop)
	env.svc.SetJTIBlocklist(bl)

	uid := uuid.New()
	if err := env.svc.LogoutAll(context.Background(), env.tenantID, uid, uuid.Nil); err != nil {
		t.Fatalf("LogoutAll: %v", err)
	}
	key := fmt.Sprintf("ggid:revoked_before:%s:%s", env.tenantID, uid)
	if !env.mr.Exists(key) {
		t.Fatal("LogoutAll must write the revoked-before watermark: the gateway never queries the sessions table, DB-only revocation leaves access tokens valid until exp")
	}
}

func TestLogoutDegradedTrackingWatermarkFallback_r957(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })

	cfg := conf.Default()
	refreshRepo := newTaRefreshRepo()
	tokenSvc, err := NewTokenService(newTaKeyProvider(), "ggid-test", "ggid", time.Hour, refreshRepo, rdb)
	if err != nil {
		t.Fatalf("NewTokenService: %v", err)
	}
	sessionSvc := NewSessionService(newTaSessionRepo())
	chain := authprovider.NewChain(authprovider.NewLocalProvider(&taLocalStore{creds: map[string]*authprovider.LocalCredential{}}))
	svc := NewAuthService(cfg, chain, newTaCredRepo(), tokenSvc, sessionSvc, NewPasswordService(cfg.Password, newTaCredRepo(), rdb), NewRateLimiter(rdb), NewNoopIdentityClient(), NewMFAService(newMockMFARepo()))
	bl := ggidauth.NewJTIBlocklist(rdb)
	t.Cleanup(bl.Stop)
	svc.SetJTIBlocklist(bl)

	tid, uid := uuid.New(), uuid.New()
	refresh := "r957-untracked-session-refresh"
	// Orphan session: SessionID never persisted (the fail-open INSERT case).
	refreshRepo.tokens[hashToken(refresh)] = &domain.RefreshToken{
		ID: uuid.New(), TenantID: tid, UserID: uid, SessionID: uuid.Nil,
		TokenHash: hashToken(refresh), ExpiresAt: time.Now().Add(time.Hour),
	}

	if err := svc.Logout(context.Background(), refresh); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	key := fmt.Sprintf("ggid:revoked_before:%s:%s", tid, uid)
	if !mr.Exists(key) {
		t.Fatal("Logout with untracked session must fall back to the revoked-before watermark: no jti was ever persisted, so the JTI blocklist can never fire for this family")
	}
}
