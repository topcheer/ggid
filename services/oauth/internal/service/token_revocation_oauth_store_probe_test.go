package service

import (
	"context"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/google/uuid"
)

// sdk/swift (2026-12-08): two revocation gaps a native public client hit on a
// live deployment, both surfaced while building the browser-less sign-out of
// sdk/swift:
//
//  1. /oauth/revoke's proof-of-possession gate rejected every OAuth-issued
//     (DB-stored) refresh token, because IsRefreshTokenLive only consulted the
//     auth service's Redis index -> 401 invalid_client, token live for 30 days.
//  2. Revoking an access token never cascaded to its sibling refresh tokens:
//     the cascade bound the `aud` client_id STRING to the uuid client_id column.

func storeProbeRefreshToken(t *testing.T, repo *repository.MemoryIDTokenRepository, token string, expires time.Time, used, revoked bool) {
	t.Helper()
	if err := repo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  uuid.New(),
		ClientID:  uuid.New(),
		UserID:    uuid.New(),
		TokenHash: hashTokenSHA256(token),
		Scope:     []string{"openid", "offline_access"},
		ExpiresAt: expires,
		Used:      used,
		Revoked:   revoked,
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("StoreRefreshToken: %v", err)
	}
}

func TestIsRefreshTokenLive_OAuthIssuedToken(t *testing.T) {
	repo := repository.NewMemoryIDTokenRepository()
	svc := NewOAuthService(nil, nil, repo, nil, "test-issuer") // no Redis: token store is the only tier
	now := time.Now()

	const live = "oauth-issued-live-refresh-token"
	if svc.IsRefreshTokenLive(live) {
		t.Fatal("unknown token reported live")
	}
	storeProbeRefreshToken(t, repo, live, now.Add(time.Hour), false, false)
	for i := 0; i < 3; i++ { // the probe is non-consuming
		if !svc.IsRefreshTokenLive(live) {
			t.Fatalf("probe %d: stored token reported dead", i)
		}
	}

	for name, tc := range map[string]struct {
		expires time.Time
		used    bool
		revoked bool
	}{
		"expired":  {now.Add(-time.Minute), false, false},
		"used":     {now.Add(time.Hour), true, false},
		"revoked":  {now.Add(time.Hour), false, true},
		"rotated":  {now.Add(time.Hour), true, true},
		"zero exp": {time.Time{}, false, false},
	} {
		t.Run(name+" is not live", func(t *testing.T) {
			token := "oauth-issued-" + name
			storeProbeRefreshToken(t, repo, token, tc.expires, tc.used, tc.revoked)
			if svc.IsRefreshTokenLive(token) {
				t.Fatalf("%s record reported live", name)
			}
		})
	}

	t.Run("revocation flips the probe", func(t *testing.T) {
		const victim = "oauth-issued-revoked-refresh-token"
		storeProbeRefreshToken(t, repo, victim, now.Add(time.Hour), false, false)
		if !svc.IsRefreshTokenLive(victim) {
			t.Fatal("token not live before revocation")
		}
		if err := svc.RevokeToken(victim, "refresh_token"); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		if svc.IsRefreshTokenLive(victim) {
			t.Fatal("token still live after RevokeToken")
		}
	})

	t.Run("JWT-shaped input is refused even when a row exists", func(t *testing.T) {
		const jwt = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln"
		storeProbeRefreshToken(t, repo, jwt, now.Add(time.Hour), false, false)
		if svc.IsRefreshTokenLive(jwt) {
			t.Fatal("JWT-shaped string reported live")
		}
	})

	t.Run("no token store", func(t *testing.T) {
		bare := NewOAuthService(nil, nil, nil, nil, "test-issuer")
		if bare.IsRefreshTokenLive(live) {
			t.Fatal("token reported live without a store")
		}
	})
}

func TestResolveClientUUID(t *testing.T) {
	tenantID := uuid.New()
	rowID := uuid.New()
	legacyID := uuid.New()
	repo := repository.NewMemoryClientRepository()
	for _, c := range []*domain.OAuthClient{
		{ID: rowID, TenantID: tenantID, ClientID: "gcid_swift_test", Enabled: true},
		{ID: legacyID, TenantID: tenantID, ClientID: legacyID.String(), Enabled: true},
	} {
		if err := repo.CreateClient(context.Background(), c); err != nil {
			t.Fatalf("CreateClient: %v", err)
		}
	}
	svc := NewOAuthService(repo, nil, nil, nil, "test-issuer")

	if got := svc.resolveClientUUID(tenantID, "gcid_swift_test"); got != rowID {
		t.Fatalf("client_id string resolved to %s, want the row uuid %s", got, rowID)
	}
	if got := svc.resolveClientUUID(tenantID, legacyID.String()); got != legacyID {
		t.Fatalf("uuid-shaped client_id resolved to %s, want %s", got, legacyID)
	}
	if got := svc.resolveClientUUID(tenantID, "gcid_missing"); got != uuid.Nil {
		t.Fatalf("unknown client resolved to %s, want nil", got)
	}
	if got := svc.resolveClientUUID(tenantID, ""); got != uuid.Nil {
		t.Fatalf("empty client_id resolved to %s, want nil", got)
	}
	bare := NewOAuthService(nil, nil, nil, nil, "test-issuer")
	if got := bare.resolveClientUUID(tenantID, "gcid_swift_test"); got != uuid.Nil {
		t.Fatalf("no client registry resolved to %s, want nil", got)
	}
}
