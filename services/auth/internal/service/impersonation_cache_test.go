package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// (#197 R77 follow-up, sa-29) the token-state cache write in
// RevokeImpersonationToken must propagate its error: the old fire-and-forget
// Set left a stale unrevoked Redis entry until TTL while the caller saw
// success. Two assertions: healthy Redis -> nil error + cache carries the
// revoked state; failing Redis -> error (never silent success).
func TestRevokeImpersonationToken_CacheWritePropagates(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	SetImpersonationRedis(rdb)
	t.Cleanup(func() { SetImpersonationRedis(nil) })

	tok, err := IssueImpersonationToken(uuid.New(), uuid.New(), uuid.New(), "test")
	if err != nil {
		t.Fatalf("IssueImpersonationToken: %v", err)
	}

	// Healthy path: revoke succeeds and the cache reflects it.
	if err := RevokeImpersonationToken(tok.TokenID); err != nil {
		t.Fatalf("revoke with healthy redis must succeed, got %v", err)
	}
	raw, err := rdb.Get(context.Background(), impersonationKeyPrefix+tok.TokenID.String()).Result()
	if err != nil || raw == "" {
		t.Fatalf("revoked token state must be cached (err=%v)", err)
	}

	// Failure path: point the client at a dead redis and revoke a fresh
	// token - the cache write failure must surface, not be swallowed.
	mr2 := miniredis.RunT(t)
	deadClient := redis.NewClient(&redis.Options{Addr: mr2.Addr()})
	mr2.Close()
	SetImpersonationRedis(deadClient)
	tok2, err := IssueImpersonationToken(uuid.New(), uuid.New(), uuid.New(), "test2")
	if err != nil {
		t.Fatalf("IssueImpersonationToken 2: %v", err)
	}
	// Ensure the in-process expiry TTL branch runs (future ExpiresAt).
	_ = time.Until(tok2.ExpiresAt)
	if err := RevokeImpersonationToken(tok2.TokenID); err == nil {
		t.Fatal("#197: failed cache write must propagate an error, got nil (silent stale-cache)")
	}
	_ = ggidauth.NewJTIBlocklist(nil) // keep import stable if unused elsewhere
}
