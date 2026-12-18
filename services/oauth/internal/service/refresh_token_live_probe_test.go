package service

import (
	"context"
	"testing"
	"time"
)

// Pentest 2026-12-01 (S2 follow-up): a live opaque refresh token POSTed to the
// public-client /oauth/revoke route was rejected by the proof-of-possession
// gate (IntrospectToken is JWT-only) with 401 invalid_client, so the refresh
// token survived logout. IsRefreshTokenLive is the non-consuming liveness
// probe that closes that gap; these tests pin its contract.

func rtIndexKey(token string) string { return "ggid:rt:" + hashTokenSHA256(token) }

func TestIsRefreshTokenLive_Contract(t *testing.T) {
	const live = "s2-live-refresh-token-opaque"

	t.Run("unknown token is not live", func(t *testing.T) {
		svc := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		svc.SetRedisClient(newFakeRedisRdb())
		if svc.IsRefreshTokenLive("no-such-token") {
			t.Fatal("unknown token reported live")
		}
	})

	t.Run("indexed token is live and the probe does not consume it", func(t *testing.T) {
		rdb := newFakeRedisRdb()
		svc := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		svc.SetRedisClient(rdb)
		if err := rdb.Set(context.Background(), rtIndexKey(live), `{"tenant":"t1"}`, time.Hour); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ { // repeated probes must be side-effect free
			if !svc.IsRefreshTokenLive(live) {
				t.Fatalf("probe %d: indexed token reported dead", i)
			}
		}
		if v, _ := rdb.Get(context.Background(), rtIndexKey(live)); v == "" {
			t.Fatal("probe consumed the index entry")
		}
	})

	t.Run("revoked token is no longer live", func(t *testing.T) {
		rdb := newFakeRedisRdb()
		svc := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		svc.SetRedisClient(rdb)
		_ = rdb.Set(context.Background(), rtIndexKey(live), `{"tenant":"t1"}`, time.Hour)
		if err := svc.RevokeToken(live, "refresh_token"); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		if svc.IsRefreshTokenLive(live) {
			t.Fatal("token still live after RevokeToken")
		}
	})

	t.Run("JWT-shaped input is refused", func(t *testing.T) {
		rdb := newFakeRedisRdb()
		svc := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		svc.SetRedisClient(rdb)
		const jwt = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln"
		// Even if someone managed to plant a key for it, access tokens are
		// IntrospectToken's business -- the probe must not vouch for them.
		_ = rdb.Set(context.Background(), rtIndexKey(jwt), `{"tenant":"t1"}`, time.Hour)
		if svc.IsRefreshTokenLive(jwt) {
			t.Fatal("JWT-shaped string reported live")
		}
	})

	t.Run("nil service / nil redis / empty token are not live", func(t *testing.T) {
		var nilSvc *OAuthService
		if nilSvc.IsRefreshTokenLive(live) {
			t.Fatal("nil service reported live")
		}
		svc := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		if svc.IsRefreshTokenLive(live) {
			t.Fatal("nil redis reported live")
		}
		svc.SetRedisClient(newFakeRedisRdb())
		if svc.IsRefreshTokenLive("") {
			t.Fatal("empty token reported live")
		}
	})
}
