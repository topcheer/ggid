package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// jtiOf decodes the JWT payload (no verification - it is our own mint) and
// returns the jti claim.
func jtiOf(t *testing.T, token string) string {
	t.Helper()
	part := token
	if i := indexByte(token, '.'); i > 0 {
		part = token[i+1:]
	}
	if i := indexByte(part, '.'); i > 0 {
		part = part[:i]
	}
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		t.Fatalf("decode jwt payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	j, _ := claims["jti"].(string)
	if j == "" {
		t.Fatal("access token carries no jti claim")
	}
	return j
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// Pentest 2026-12-01 (S2-2): every access token minted by the refresh grant
// must be registered under its session so a later logout can sweep rotated-
// away tokens. Before the fix the oauth service never tracked jtis at all.
func TestRefreshToken_RegistersNewAccessJTIUnderSession(t *testing.T) {
	svc, clientRepo, tokenRepo, _ := newFamilyTestService()
	client := addRefreshClient(t, clientRepo, "jti-registry-client")

	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc.SetJTIRegistry(rdb)

	sessionID := uuid.New()
	seed := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  client.ID,
		UserID:    uuid.New(),
		SessionID: sessionID,
		TokenHash: hashTokenSHA256("seed-rt-registry"),
		Scope:     []string{"openid", "profile"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := tokenRepo.StoreRefreshToken(context.Background(), seed); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "seed-rt-registry",
		ClientID:     "jti-registry-client",
	})
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}

	bl := ggidauth.NewJTIBlocklist(rdb)
	key := "ggid:sess_jti:" + sessionID.String()
	if !mr.Exists(key) {
		t.Fatal("refresh grant did not register the new access token under the session")
	}
	card, err := rdb.ZCard(context.Background(), key).Result()
	if err != nil || card != 1 {
		t.Fatalf("registry zcard=%d err=%v, want 1", card, err)
	}

	// The session sweep must now kill exactly the freshly minted access token.
	newJTI := jtiOf(t, resp.AccessToken)
	if bl.IsRevoked(context.Background(), newJTI) {
		t.Fatal("fresh access token must not be revoked before any logout")
	}
	n, err := bl.RevokeSessionJTIs(context.Background(), sessionID.String())
	if err != nil || n != 1 {
		t.Fatalf("RevokeSessionJTIs: n=%d err=%v, want 1/nil", n, err)
	}
	if !bl.IsRevoked(context.Background(), newJTI) {
		t.Fatal("session revocation did not blocklist the refresh-minted access token")
	}
}

// Tokens issued for a refresh token with no session (legacy / client-only
// records) are still minted; the registry call is a no-op, never an error.
func TestRefreshToken_NoSession_SkipsRegistrySafely(t *testing.T) {
	svc, clientRepo, tokenRepo, _ := newFamilyTestService()
	client := addRefreshClient(t, clientRepo, "jti-nosession-client")

	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc.SetJTIRegistry(rdb)

	seed := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  client.ID,
		UserID:    uuid.New(),
		TokenHash: hashTokenSHA256("seed-rt-nosession"),
		Scope:     []string{"openid"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := tokenRepo.StoreRefreshToken(context.Background(), seed); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "seed-rt-nosession",
		ClientID:     "jti-nosession-client",
	})
	if err != nil {
		t.Fatalf("RefreshToken without session: %v", err)
	}
	if resp.AccessToken == "" {
		t.Fatal("expected an access token")
	}
	if keys := mr.Keys(); len(keys) != 0 {
		t.Fatalf("no registry keys expected for a session-less refresh token, got %v", keys)
	}
}

// Pentest 2026-12-01 (S2-6b): the theft response must also kill the access
// tokens the session already minted. Before the fix, reuse only revoked the
// refresh family - the access token issued alongside the stolen refresh
// token stayed valid until exp (verified live against auth.ggid.dev).
func TestRefreshToken_Reuse_SweepsSessionAccessTokens(t *testing.T) {
	svc, clientRepo, tokenRepo, fam := newFamilyTestService()
	client := addRefreshClient(t, clientRepo, "jti-theft-client")
	familyID := uuid.New().String()

	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc.SetJTIRegistry(rdb)

	sessionID := uuid.New()
	seed := &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: testTenantID, ClientID: client.ID,
		UserID: uuid.New(), SessionID: sessionID, FamilyID: familyID,
		TokenHash: hashTokenSHA256("seed-rt-theft"),
		Scope:     []string{"openid"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := tokenRepo.StoreRefreshToken(context.Background(), seed); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}

	// Legitimate rotation: seed -> (AT_live, RT_live); AT_live is registered
	// under the session exactly as a real browser session would be.
	first, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "seed-rt-theft",
		ClientID:     "jti-theft-client",
	})
	if err != nil {
		t.Fatalf("initial RefreshToken: %v", err)
	}
	liveJTI := jtiOf(t, first.AccessToken)
	bl := ggidauth.NewJTIBlocklist(rdb)
	if bl.IsRevoked(context.Background(), liveJTI) {
		t.Fatal("live access token must not be revoked before any reuse")
	}

	// Replay of the consumed seed is the theft signal (RFC 6749 §10.4).
	_, err = svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: "seed-rt-theft",
		ClientID:     "jti-theft-client",
	})
	if err == nil {
		t.Fatal("replayed refresh token must be rejected")
	}

	// Family half of the response (pre-existing behavior, must not regress).
	if len(fam.theft) != 1 || fam.theft[0] != familyID {
		t.Errorf("theft = %v, want [%s]", fam.theft, familyID)
	}
	// Access-token half (the fix): the live access token minted for the
	// compromised session must now be blocklisted.
	if !bl.IsRevoked(context.Background(), liveJTI) {
		t.Fatal("refresh reuse revoked the family but left the session's minted access token valid")
	}
	if mr.Exists("ggid:sess_jti:" + sessionID.String()) {
		t.Fatal("session jti registry should be swept after the theft response")
	}
}
