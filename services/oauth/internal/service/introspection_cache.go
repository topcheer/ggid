package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

type CachedIntrospection struct {
	Active   bool      `json:"active"`
	Scope    string    `json:"scope"`
	ClientID string    `json:"client_id"`
	Expiry   time.Time `json:"expiry"`
	CachedAt time.Time `json:"cached_at"`
	// Resp (#302 R123) full response projection for the hot introspection
	// path - the legacy four fields are a lossy summary that cannot feed
	// the handler (masking needs TenantID, the response needs everything).
	Resp *IntrospectionResponse `json:"-"`
}

type CacheStats struct {
	Hits          int `json:"hits"`
	Misses        int `json:"misses"`
	Sets          int `json:"sets"`
	Invalidations int `json:"invalidations"`
}

type IntrospectionCache struct {
	mu          sync.RWMutex
	cache       map[string]*CachedIntrospection
	activeTTL   time.Duration
	inactiveTTL time.Duration
	ttl         time.Duration
	stats       CacheStats
}

func NewIntrospectionCache() *IntrospectionCache {
	return &IntrospectionCache{
		cache:       make(map[string]*CachedIntrospection),
		activeTTL:   60 * time.Second,
		inactiveTTL: 5 * time.Minute,
		ttl:         60 * time.Second,
	}
}

func (c *IntrospectionCache) GetCachedIntrospection(token string) (*CachedIntrospection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := hashToken(token)
	entry, ok := c.cache[key]
	if !ok {
		c.stats.Misses++
		return nil, false
	}
	if time.Since(entry.CachedAt) > c.ttlFor(entry) {
		c.stats.Misses++
		return nil, false
	}
	c.stats.Hits++
	return entry, true
}

func (c *IntrospectionCache) SetCachedIntrospection(token string, result *CachedIntrospection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := hashToken(token)
	result.CachedAt = time.Now()
	// SECURITY: Bound cache size to prevent memory exhaustion via token flood.
	const maxEntries = 10000
	if len(c.cache) >= maxEntries {
		// Evict a random expired or oldest entry.
		for k, v := range c.cache {
			if time.Since(v.CachedAt) > c.ttlFor(v) {
				delete(c.cache, k)
				break
			}
		}
		// Still full — evict arbitrary entry.
		if len(c.cache) >= maxEntries {
			for k := range c.cache {
				delete(c.cache, k)
				break
			}
		}
	}
	c.cache[key] = result
	c.stats.Sets++
}

// GetIntrospection (#302 R123) full-response read for the hot path.
func (c *IntrospectionCache) GetIntrospection(token string) (*IntrospectionResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := hashToken(token)
	entry, ok := c.cache[key]
	if !ok || time.Since(entry.CachedAt) > c.ttlFor(entry) {
		c.stats.Misses++
		return nil, false
	}
	if entry.Resp == nil {
		return nil, false
	}
	c.stats.Hits++
	return entry.Resp, true
}

// SetIntrospection (#302 R123) caches a full response. Only ACTIVE results
// are stored: an inactive result can stem from a transient DB-tier
// fail-closed deny (pool blip -> IsTokenRevoked treats error as revoked),
// and pinning that for minutes would manufacture a denial; JWTs are
// immutable so an active entry can only be invalidated by revocation,
// which RevokeToken propagates via InvalidateCache.
func (c *IntrospectionCache) SetIntrospection(token string, resp *IntrospectionResponse) {
	if resp == nil || !resp.Active {
		return
	}
	// (#304 R124) clamp the cache TTL to the token's own exp: the hit path
	// never re-consults the JWT, so without this a token expiring
	// mid-window would introspect active:true for up to the full TTL past
	// exp (RFC 7662 violation). Strict comparison, no clock leeway - exp
	// is evaluated against the issuing server's own clock. The clamped
	// TTL is carried on the entry (sa-219 GAP-2: the original inline write
	// computed the clamp but never stored it, leaving ttlFor at 60s) and
	// the 10k bound + eviction is enforced inline (sa-219 GAP-1: the
	// original write stopped delegating to SetCachedIntrospection and lost
	// the bound).
	ttl := c.activeTTL
	if resp.Exp > 0 {
		if until := time.Until(time.Unix(resp.Exp, 0).UTC()); until < ttl {
			ttl = until
		}
	}
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := hashToken(token)
	// SECURITY: Bound cache size to prevent memory exhaustion via token flood.
	const maxEntries = 10000
	if len(c.cache) >= maxEntries {
		for k, v := range c.cache {
			if time.Since(v.CachedAt) > c.ttlFor(v) {
				delete(c.cache, k)
				break
			}
		}
		if len(c.cache) >= maxEntries {
			for k := range c.cache {
				delete(c.cache, k)
				break
			}
		}
	}
	c.cache[key] = &CachedIntrospection{
		Active:   true,
		Scope:    resp.Scope,
		ClientID: resp.ClientID,
		Expiry:   time.Unix(resp.Exp, 0).UTC(),
		Resp:     resp,
		CachedAt: time.Now(),
	}
	c.stats.Sets++
}

func (c *IntrospectionCache) InvalidateCache(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := hashToken(token)
	delete(c.cache, key)
	c.stats.Invalidations++
}

func (c *IntrospectionCache) GetStats() CacheStats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stats
}

func (c *IntrospectionCache) ttlFor(entry *CachedIntrospection) time.Duration {
	if !entry.Active {
		return c.inactiveTTL
	}
	// (#304 R124, sa-219 GAP-2) an ACTIVE entry also expires with the token
	// itself: a token expiring mid-window must not introspect active past
	// exp for the remainder of the 60s TTL (RFC 7662). Strict - no leeway.
	if entry.Expiry.Unix() > 0 {
		if until := time.Until(entry.Expiry); until < c.activeTTL {
			return until
		}
	}
	return c.activeTTL
}

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// ctx-compatible methods for existing test compatibility
func (c *IntrospectionCache) Set(ctx context.Context, key string, data map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache[key] = &CachedIntrospection{
		Active:   true,
		CachedAt: time.Now(),
	}
	c.cache[key].Scope, _ = data["scope"].(string)
	c.cache[key].ClientID, _ = data["sub"].(string)
	c.stats.Sets++
}

func (c *IntrospectionCache) Get(ctx context.Context, key string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[key]
	if !ok {
		c.stats.Misses++
		return nil
	}
	if time.Since(entry.CachedAt) > c.ttl {
		c.stats.Misses++
		return nil
	}
	c.stats.Hits++
	return map[string]any{
		"sub":    entry.ClientID,
		"scope":  entry.Scope,
		"active": entry.Active,
	}
}

func (c *IntrospectionCache) Invalidate(ctx context.Context, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.cache, key)
	c.stats.Invalidations++
}

func (c *IntrospectionCache) InvalidateAll(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache = make(map[string]*CachedIntrospection)
}
