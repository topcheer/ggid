package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ggid/ggid/pkg/sysconfig"
)

// (#1002 R77) sysconfig rate-limit values were only read when a bucket was
// CREATED; Allow() refreshes lastRefill on every call (429-rejected retries
// included), so a continuously-active key never re-read the tenant's
// config - runtime limit changes (e.g. incident-response tightening against
// a throttled abuser) silently failed to apply. Buckets now re-read at most
// once per bucketCfgRecheckInterval.

type fakeSysconfigStore struct {
	sysconfig.SystemConfig
}

func (f *fakeSysconfigStore) Get(tenantID string) sysconfig.SystemConfig { return f.SystemConfig }
func (f *fakeSysconfigStore) Set(ctx context.Context, tenantID, key, value string) error {
	return nil
}
func (f *fakeSysconfigStore) Reset(ctx context.Context, tenantID, key string) error {
	return nil
}
func (f *fakeSysconfigStore) GetAll(tenantID string) []sysconfig.ConfigKey { return nil }
func (f *fakeSysconfigStore) Close() error {
	return nil
}

func verifiedTenantReq(tenantID string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := context.WithValue(r.Context(), TenantIDKey, tenantID)
	ctx = context.WithValue(ctx, TenantVerifiedKey, true)
	return r.WithContext(ctx)
}

func TestTokenBucketHotReload_R1002(t *testing.T) {
	store := &fakeSysconfigStore{SystemConfig: sysconfig.SystemConfig{
		GatewayRateLimitTokens:       100,
		GatewayRateLimitRefillPerSec: 100,
	}}
	tbl := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens:    1000,
		DefaultRefillPerSec: 1000,
	})
	tbl.SetSysconfigStore(store)

	r := verifiedTenantReq("t-hotreload")
	b := tbl.getBucket("t-hotreload:1.2.3.4", "default", r)
	if b.maxTokens != 100 {
		t.Fatalf("creation path: expected sysconfig maxTokens 100, got %v", b.maxTokens)
	}

	// Simulate an admin tightening the tenant's limits at runtime.
	store.SystemConfig.GatewayRateLimitTokens = 10
	store.SystemConfig.GatewayRateLimitRefillPerSec = 5

	// Before the recheck interval elapses the stale bucket is still served
	// (bounded staleness, same shape as the store's own posTTL).
	b2 := tbl.getBucket("t-hotreload:1.2.3.4", "default", r)
	if b2.maxTokens != 100 {
		t.Fatalf("pre-interval: expected stale 100, got %v", b2.maxTokens)
	}

	// Once the interval elapses, the SAME live bucket picks up the new values
	// without being recreated (token ledger preserved, clamped to new max).
	b.mu.Lock()
	b.cfgCheckedAt = time.Now().Add(-2 * bucketCfgRecheckInterval)
	b.mu.Unlock()
	b3 := tbl.getBucket("t-hotreload:1.2.3.4", "default", r)
	if b3 != b {
		t.Fatalf("expected the same bucket instance, got a new one (recreation would lose the ledger)")
	}
	if b3.maxTokens != 10 || b3.refillRate != 5 {
		t.Fatalf("post-interval: expected tightened (10,5), got (%v,%v)", b3.maxTokens, b3.refillRate)
	}
	if b3.Tokens() > 10 {
		t.Fatalf("tokens must clamp to the new max, got %v", b3.Tokens())
	}
}

func TestTokenBucketUpdateParamsZeroSafe_R1002(t *testing.T) {
	b := NewTokenBucket(500, 100)
	// Partial/empty store entries must not zero out a working bucket.
	b.UpdateParams(0, 0)
	if b.maxTokens != 500 || b.refillRate != 100 {
		t.Fatalf("zero UpdateParams must be a no-op, got (%v,%v)", b.maxTokens, b.refillRate)
	}
	b.UpdateParams(50, 10)
	if b.maxTokens != 50 || b.refillRate != 10 || b.Tokens() > 50 {
		t.Fatalf("UpdateParams(50,10): got (%v,%v) tokens=%v", b.maxTokens, b.refillRate, b.Tokens())
	}
}

func TestTokenBucketHotReload_AnonymousKeysDontSpin_R1002(t *testing.T) {
	store := &fakeSysconfigStore{SystemConfig: sysconfig.SystemConfig{
		GatewayRateLimitTokens:       100,
		GatewayRateLimitRefillPerSec: 100,
	}}
	tbl := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens:    1000,
		DefaultRefillPerSec: 1000,
	})
	tbl.SetSysconfigStore(store)

	// Anonymous request: no verified tenant, bucket keeps tier defaults and
	// the staleness stamp is refreshed so the check does not spin per call.
	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	b := tbl.getBucket("anon-key:9.9.9.9", "default", anon)
	if b.maxTokens != 1000 {
		t.Fatalf("anonymous key: expected tier default 1000, got %v", b.maxTokens)
	}
	b.mu.Lock()
	b.cfgCheckedAt = time.Now().Add(-2 * bucketCfgRecheckInterval)
	b.mu.Unlock()
	tbl.maybeRefreshBucketConfig(b, anon)
	b.mu.Lock()
	stale := time.Since(b.cfgCheckedAt) >= bucketCfgRecheckInterval
	b.mu.Unlock()
	if stale {
		t.Fatal("anonymous key: cfgCheckedAt must be re-stamped to avoid per-call store hits")
	}
}
