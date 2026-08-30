package service

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/ggid/ggid/pkg/errors"
	goredis "github.com/redis/go-redis/v9"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// testRedisAdapter adapts *redis.Client to the service.RedisCmdable subset
// (server.go's redisAdapter lives in the server package - import cycle here).
type testRedisAdapter struct{ c *goredis.Client }

func (a *testRedisAdapter) Set(ctx context.Context, k string, v any, ttl time.Duration) error {
	return a.c.Set(ctx, k, v, ttl).Err()
}
func (a *testRedisAdapter) SetNX(ctx context.Context, k string, v any, ttl time.Duration) (bool, error) {
	return a.c.SetNX(ctx, k, v, ttl).Result()
}
func (a *testRedisAdapter) Get(ctx context.Context, k string) (string, error) {
	return a.c.Get(ctx, k).Result()
}
func (a *testRedisAdapter) GetDel(ctx context.Context, k string) (string, error) {
	return a.c.GetDel(ctx, k).Result()
}
func (a *testRedisAdapter) Del(ctx context.Context, k string) error {
	return a.c.Del(ctx, k).Err()
}
func (a *testRedisAdapter) ZAdd(ctx context.Context, k string, score float64, member string) error {
	return a.c.ZAdd(ctx, k, goredis.Z{Score: score, Member: member}).Err()
}

// infraErrPool answers EVERY QueryRow with a non-ErrNoRows infra-style error
// (#34): simulates a DB outage during the auth-store fallback lookup.
type infraErrPool struct{}

func (p *infraErrPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("connection refused (simulated)") }}
}
func (p *infraErrPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, stderrors.New("not implemented")
}
func (p *infraErrPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

// (#34) A transient DB outage in lookupAuthRefreshToken must surface as a
// 500-class Internal error, not fall through to the generic 400 invalid
// token - the GetDel already consumed the one-time Redis entry, so the
// token is bricked and the client must be told it was a server fault.
func TestRefreshToken_AuthStoreInfraError_ReturnsInternal(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	mr := miniredis.RunT(t)
	svc.SetRedisClient(&testRedisAdapter{c: goredis.NewClient(&goredis.Options{Addr: mr.Addr()})})
	svc.SetPool(&infraErrPool{})

	client := &domain.OAuthClient{
		ClientID:   "infra-client",
		TenantID:   testTenantID,
		Type:       domain.ClientTypePublic,
		Enabled:    true,
		GrantTypes: []string{"refresh_token"},
	}
	if err := clientRepo.CreateClient(t.Context(), client); err != nil {
		t.Fatalf("seed client: %v", err)
	}

	const refreshToken = "infra-outage-token-string"
	// Seed the one-time Redis fast-path entry the lookup consumes first.
	mr.Set("ggid:rt:"+hashTokenSHA256(refreshToken), uuid.New().String())

	_, err := svc.RefreshToken(t.Context(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		ClientID:     "infra-client",
		RefreshToken: refreshToken,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	gerr, ok := errors.AsGGIDError(err)
	if !ok {
		t.Fatalf("expected GGIDError, got %T: %v", err, err)
	}
	if gerr.Code != errors.ErrInternal {
		t.Fatalf("expected internal (500-class), got code=%q msg=%v", gerr.Code, err)
	}
}

// (#34) Not-found stays 400-class: a token missing from BOTH stores keeps
// the Unauthenticated fall-through (pre-#31 behavior preserved).
func TestRefreshToken_AuthStoreNotFound_StaysUnauthenticated(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	mr := miniredis.RunT(t)
	svc.SetRedisClient(&testRedisAdapter{c: goredis.NewClient(&goredis.Options{Addr: mr.Addr()})})
	svc.SetPool(&infraErrPool{}) // Query errors would surface if misrouted

	client := &domain.OAuthClient{
		ClientID:   "nf-client",
		TenantID:   testTenantID,
		Type:       domain.ClientTypePublic,
		Enabled:    true,
		GrantTypes: []string{"refresh_token"},
	}
	if err := clientRepo.CreateClient(t.Context(), client); err != nil {
		t.Fatalf("seed client: %v", err)
	}

	// No Redis key seeded: GetDel misses -> lookup returns a plain
	// not-found error BEFORE touching the pool -> must stay 400-class.
	_, err := svc.RefreshToken(t.Context(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		ClientID:     "nf-client",
		RefreshToken: "never-issued-token",
	})
	gerr, ok := errors.AsGGIDError(err)
	if !ok {
		t.Fatalf("expected GGIDError, got %T: %v", err, err)
	}
	if gerr.Code != errors.ErrUnauthenticated {
		t.Fatalf("expected unauthenticated (400-class), got code=%q", gerr.Code)
	}
}
