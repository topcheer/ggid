package server

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// (#986 R68) STATUS - never wired in production: identity cmd/main.go
// builds no Redis-backed cache and newRebacCache/SetReBACCache have zero
// production callers, so every ReBAC check currently hits the DB directly.
// This is a latent optimization layer, not an active one. DO NOT wire it up
// as-is: InvalidateOnWrite walks the ENTIRE Redis keyspace TWICE per tuple
// write (go-redis SCAN with MATCH filters results but does not bound the
// scan), and CachedDirectSubjects never caches empty results (zero-member
// relations re-hit the DB every call). Wiring requires versioned keys (or a
// per-relation SADD index set) plus empty-result caching first.

// rebacCache wraps a relationTupleRepo with Redis caching for Check results.
// Cache key: ggid:rebac:{tenant}:{ns}:{obj}#{rel}@{subject}
// TTL: 60s (short — balances performance with permission change propagation).
// Invalidate on WriteTuple/DeleteTuple.
type rebacCache struct {
	repo *relationTupleRepo
	rdb  *redis.Client
	ttl  time.Duration
}

func newRebacCache(repo *relationTupleRepo, rdb *redis.Client) *rebacCache {
	return &rebacCache{
		repo: repo,
		rdb:  rdb,
		ttl:  60 * time.Second,
	}
}

// cacheKey builds the Redis key for a check result.
func rebacCacheKey(tenantID, ns, obj, rel, subject string) string {
	return fmt.Sprintf("ggid:rebac:%s:%s:%s#%s@%s", tenantID, ns, obj, rel, subject)
}

// CheckWithCache first checks Redis, falls back to repo.Check, caches result.
func (c *rebacCache) CheckWithCache(ctx context.Context, req CheckRequest) CheckResponse {
	if c.rdb == nil {
		// No Redis — direct DB check.
		return c.repo.Check(ctx, req)
	}

	key := rebacCacheKey(req.TenantID.String(), req.Namespace, req.Object, req.Relation, req.Subject)

	// Try cache.
	val, err := c.rdb.Get(ctx, key).Result()
	if err == nil {
		allowed := val == "1"
		return CheckResponse{Allowed: allowed, Reason: "cached"}
	}

	// Cache miss — query DB.
	resp := c.repo.Check(ctx, req)

	// Cache result (best-effort, don't block on errors).
	cachedVal := "0"
	if resp.Allowed {
		cachedVal = "1"
	}
	_ = c.rdb.Set(ctx, key, cachedVal, c.ttl).Err()

	return resp
}

// InvalidateOnWrite clears cached check results when tuples change.
// Called by WriteTuple/DeleteTuple (#904 R38 - the call sites live in
// rebacWriteTuple/rebacDeleteTuple after a successful repo write).
func (c *rebacCache) InvalidateOnWrite(ctx context.Context, tenantID, ns, obj string) {
	if c.rdb == nil {
		return
	}
	// Delete all cached checks for this object. Two key families share the
	// object scope: per-check results (#*) and the direct-subjects set (ds:).
	for _, pattern := range invalidatePatterns(tenantID, ns, obj) {
		iter := c.rdb.Scan(ctx, 0, pattern, 100).Iterator()
		var keys []string
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if len(keys) > 0 {
			c.rdb.Del(ctx, keys...)
		}
	}
}

// invalidatePatterns returns the Redis SCAN patterns covering every cache
// key family scoped to one (tenant, namespace, object).
func invalidatePatterns(tenantID, ns, obj string) []string {
	return []string{
		fmt.Sprintf("ggid:rebac:%s:%s:%s#*", tenantID, ns, obj),
		fmt.Sprintf("ggid:rebac:ds:%s:%s:%s:*", tenantID, ns, obj),
	}
}

// CachedDirectSubjects wraps DirectSubjects with Redis caching.
func (c *rebacCache) CachedDirectSubjects(ctx context.Context, tenantID uuid.UUID, ns, obj, rel string) ([]string, error) {
	if c.rdb == nil {
		return c.repo.DirectSubjects(ctx, tenantID, ns, obj, rel)
	}

	key := fmt.Sprintf("ggid:rebac:ds:%s:%s:%s:%s", tenantID, ns, obj, rel)

	// Try cache.
	vals, err := c.rdb.SMembers(ctx, key).Result()
	if err == nil && len(vals) > 0 {
		return vals, nil
	}

	// Cache miss — query DB.
	subjects, err := c.repo.DirectSubjects(ctx, tenantID, ns, obj, rel)
	if err != nil || len(subjects) == 0 {
		return subjects, err
	}

	// Cache result as a Redis set.
	members := make([]any, len(subjects))
	for i, s := range subjects {
		members[i] = s
	}
	pipe := c.rdb.Pipeline()
	pipe.Del(ctx, key) // Clear old set
	pipe.SAdd(ctx, key, members...)
	pipe.Expire(ctx, key, c.ttl)
	pipe.Exec(ctx)

	return subjects, nil
}
