package service

// Pentest 2026-12-01 (S2-B3): RFC 7009 revocation of a refresh token must
// also blocklist the access tokens already minted under the same session.
// Before the fix the cascade read the registry through the service-subset
// RedisCmdable (s.rdb), which never carried the raw go-redis client wired
// via SetJTIRegistry - so the sweep was a silent no-op in production and a
// logged-out session's access token stayed valid until exp (verified live
// against auth.ggid.dev).

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

func TestRevokeToken_RefreshHintCascadesToSessionAccessTokens(t *testing.T) {
	svc, clientRepo, tokenRepo, _ := newFamilyTestService()
	client := addRefreshClient(t, clientRepo, "jti-revoke-cascade-client")

	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc.SetJTIRegistry(rdb)

	// Seed a live refresh token bound to a session (same shape as the
	// production refresh-token repository record).
	sessionID := uuid.New()
	seed := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  client.ID,
		UserID:    uuid.New(),
		SessionID: sessionID,
		TokenHash: hashTokenSHA256("seed-rt-revoke-cascade"),
		Scope:     []string{"openid", "profile"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := tokenRepo.StoreRefreshToken(context.Background(), seed); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}

	// Realistic session: one legitimate refresh mints an access token whose
	// JTI is registered under sessionID, and rotates the refresh token.
	first, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "seed-rt-revoke-cascade",
		ClientID:     "jti-revoke-cascade-client",
	})
	if err != nil {
		t.Fatalf("initial RefreshToken: %v", err)
	}
	liveJTI := jtiOf(t, first.AccessToken)
	currentRT := first.RefreshToken
	if currentRT == "" {
		t.Fatal("refresh grant did not rotate a new refresh token")
	}

	bl := ggidauth.NewJTIBlocklist(rdb)
	if bl.IsRevoked(context.Background(), liveJTI) {
		t.Fatal("live access token must not be revoked before /revoke")
	}
	if !mr.Exists("ggid:sess_jti:" + sessionID.String()) {
		t.Fatal("precondition: refresh grant did not register the minted jti under the session")
	}

	// RFC 7009: the client logs out and revokes its CURRENT refresh token.
	if err := svc.RevokeToken(currentRT, "refresh_token"); err != nil {
		t.Fatalf("RevokeToken(refresh_token): %v", err)
	}

	if !bl.IsRevoked(context.Background(), liveJTI) {
		t.Fatal("RFC 7009 refresh-token revoke left the session's minted access token valid")
	}
	if mr.Exists("ggid:sess_jti:" + sessionID.String()) {
		t.Fatal("session jti registry should be swept after the revoke cascade")
	}

	// The revoked refresh token itself must no longer be redeemable.
	if _, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: currentRT,
		ClientID:     "jti-revoke-cascade-client",
	}); err == nil {
		t.Fatal("revoked refresh token was still accepted")
	}
}
