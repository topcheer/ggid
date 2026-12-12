package middleware

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/sysconfig"
)

// TokenBucket implements a classic token-bucket rate limiter.
type TokenBucket struct {
	mu           sync.Mutex
	tokens       float64
	maxTokens    float64
	refillRate   float64 // tokens per second
	lastRefill   time.Time
	cfgCheckedAt time.Time
}

// NewTokenBucket creates a new token bucket.
// maxTokens is the burst capacity; refillPerSec is the sustained rate.
func NewTokenBucket(maxTokens, refillPerSec float64) *TokenBucket {
	return &TokenBucket{
		tokens:       maxTokens,
		maxTokens:    maxTokens,
		refillRate:   refillPerSec,
		lastRefill:   time.Now(),
		cfgCheckedAt: time.Now(),
	}
}

// cfgCheckedDue reports whether the sysconfig values this bucket was built
// from are stale enough to warrant a re-read (#1002 R77).
func (tb *TokenBucket) cfgCheckedDue(ttl time.Duration) bool {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return time.Since(tb.cfgCheckedAt) >= ttl
}

// UpdateParams applies new sysconfig limits in place (#1002 R77): the
// token ledger is preserved and clamped to the new burst capacity. Only
// positive values are applied, so a missing/partial store entry cannot
// zero out a working bucket.
func (tb *TokenBucket) UpdateParams(maxTokens, refillPerSec float64) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	if maxTokens > 0 {
		tb.maxTokens = maxTokens
		if tb.tokens > tb.maxTokens {
			tb.tokens = tb.maxTokens
		}
	}
	if refillPerSec > 0 {
		tb.refillRate = refillPerSec
	}
	tb.cfgCheckedAt = time.Now()
}

// lastActivity (#352 R165) snapshots lastRefill under the bucket's own
// lock. Cleanup previously read the field holding only the limiter mutex -
// two different mutexes guarding one multi-word time.Time is a data race
// (torn read could delete an ACTIVE bucket = rate-limit reset for a
// throttled client). Lock order tbl.mu -> tb.mu is safe; no reverse order.
func (tb *TokenBucket) lastActivity() time.Time {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.lastRefill
}

// Allow tries to consume one token. Returns true if allowed, false if rate limited.
func (tb *TokenBucket) Allow() bool {
	tb.mu.Lock()
	defer tb.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(tb.lastRefill).Seconds()
	tb.tokens += elapsed * tb.refillRate
	if tb.tokens > tb.maxTokens {
		tb.tokens = tb.maxTokens
	}
	tb.lastRefill = now

	if tb.tokens >= 1 {
		tb.tokens--
		return true
	}
	return false
}

// Tokens returns the current number of available tokens (for inspection/testing).
func (tb *TokenBucket) Tokens() float64 {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.tokens
}

// MaxTokens returns the configured burst size under the bucket lock
// (#1002 follow-up, R79): since UpdateParams can retune maxTokens in place,
// an unlocked read of the field in the X-RateLimit-Limit header path is a
// Go memory-model data race (stale header value at best).
func (tb *TokenBucket) MaxTokens() float64 {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.maxTokens
}

// RetryAfter returns how many seconds until the next token is available.
func (tb *TokenBucket) RetryAfter() int {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	if tb.tokens >= 1 {
		return 0
	}
	if tb.refillRate <= 0 {
		return 1 // minimum retry window when no refill configured
	}
	deficit := 1 - tb.tokens
	secs := deficit / tb.refillRate
	return int(secs) + 1
}

// BucketRateLimitConfig configures the token-bucket rate limiter per tenant tier.
type BucketRateLimitConfig struct {
	DefaultMaxTokens    float64
	DefaultRefillPerSec float64
	TierOverrides       map[string]BucketTierConfig
	// (#MEDIUM-2) RouteOverrides maps an EXACT request path to a dedicated
	// per-IP bucket. Anonymous, expensive endpoints (tenant self-registration:
	// writes a tenant + admin user + roles and sends mail) need a far stricter
	// budget than the shared anonymous bucket. The bucket key is
	// "route:<path>:<ip>" so it never shares tokens with the general bucket,
	// and the route bucket is checked INSTEAD of (not in addition to) the
	// generic one - one request costs one token from exactly one bucket.
	RouteOverrides map[string]BucketTierConfig
}

// SelfRegisterPath is the anonymous B2B self-registration endpoint.
const SelfRegisterPath = "/api/v1/identity/tenants/self-register"

// OAuthTokenPath is the OAuth2 token endpoint (password / refresh_token /
// client_credentials grants). The password grant is the credential-stuffing
// target: without a dedicated bucket it fell into the shared anonymous
// "free" tier bucket (20 burst, 2 tokens/s = ~120/min per IP), far above the
// 10/min the legacy RateLimitConfig.TokenLimit documented (#s2-3).
const OAuthTokenPath = "/oauth/token"

// UserRegisterPath is the anonymous user registration endpoint of the auth
// service: one account per request. It sat only in the general anonymous
// bucket, whose sustained rate is right for an API and lets one address
// create accounts by the hundred per minute.
const UserRegisterPath = "/api/v1/auth/register"

// userRegisterRouteLimit returns the per-IP budget for UserRegisterPath: 60
// per hour by default (60 burst, then one a minute), tunable with
// GATEWAY_REGISTER_RATE_PER_HOUR (0 disables the override). Mobile clients
// often sit behind carrier-grade NAT, where thousands of people share one
// address, so the budget is not set as tight as tenant self-registration's.
func userRegisterRouteLimit() (BucketTierConfig, bool) {
	n := 60.0
	if v := os.Getenv("GATEWAY_REGISTER_RATE_PER_HOUR"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			n = f
		}
	}
	if n <= 0 {
		return BucketTierConfig{}, false
	}
	return BucketTierConfig{MaxTokens: n, RefillPerSec: n / 3600}, true
}

// oauthTokenRouteLimit returns the per-IP budget for OAuthTokenPath: 30 per
// minute by default (30 burst, refill 0.5/s), tunable with
// GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE (0 disables the override). The budget
// is deliberately generous enough for a NATed office login burst while
// capping sustained guessing at a quarter of the previous effective rate.
// Per-account lockout (5 failures, auth service) remains the primary control.
func oauthTokenRouteLimit() (BucketTierConfig, bool) {
	n := 30.0
	if v := os.Getenv("GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			n = f
		}
	}
	if n <= 0 {
		return BucketTierConfig{}, false
	}
	return BucketTierConfig{MaxTokens: n, RefillPerSec: n / 60}, true
}

// selfRegisterRouteLimit returns the strict per-IP budget for
// SelfRegisterPath: 5 per hour by default, tunable with
// GATEWAY_SELF_REGISTER_RATE_PER_HOUR (0 disables the override).
func selfRegisterRouteLimit() (BucketTierConfig, bool) {
	n := 5.0
	if v := os.Getenv("GATEWAY_SELF_REGISTER_RATE_PER_HOUR"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			n = f
		}
	}
	if n <= 0 {
		return BucketTierConfig{}, false
	}
	return BucketTierConfig{MaxTokens: n, RefillPerSec: n / 3600}, true
}

// BucketTierConfig defines rate limits for a specific tier.
type BucketTierConfig struct {
	MaxTokens    float64
	RefillPerSec float64
}

// DefaultBucketRateLimitConfig returns sensible defaults.
// Override with GATEWAY_RATE_LIMIT_TOKENS and GATEWAY_RATE_LIMIT_REFILL env vars.
func DefaultBucketRateLimitConfig() *BucketRateLimitConfig {
	cfg := &BucketRateLimitConfig{
		DefaultMaxTokens:    100,
		DefaultRefillPerSec: 10, // 600/min sustained
		TierOverrides: map[string]BucketTierConfig{
			"free":       {MaxTokens: 20, RefillPerSec: 2},     // 120/min
			"pro":        {MaxTokens: 100, RefillPerSec: 10},   // 600/min
			"enterprise": {MaxTokens: 1000, RefillPerSec: 100}, // 6000/min
		},
	}

	// Env var overrides (for test environments)
	if v := os.Getenv("GATEWAY_RATE_LIMIT_TOKENS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			f := float64(n)
			cfg.DefaultMaxTokens = f
			for tier := range cfg.TierOverrides {
				cfg.TierOverrides[tier] = BucketTierConfig{MaxTokens: f, RefillPerSec: f / 5}
			}
		}
	}
	if v := os.Getenv("GATEWAY_RATE_LIMIT_REFILL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			f := float64(n)
			cfg.DefaultRefillPerSec = f
			for tier := range cfg.TierOverrides {
				t := cfg.TierOverrides[tier]
				t.RefillPerSec = f
				cfg.TierOverrides[tier] = t
			}
		}
	}

	// (#MEDIUM-2) strict per-route budget for anonymous self-registration.
	// Deliberately NOT touched by the generic env overrides above - the
	// point is that loosening the general limit must not loosen this one.
	cfg.RouteOverrides = map[string]BucketTierConfig{}
	if ov, ok := selfRegisterRouteLimit(); ok {
		cfg.RouteOverrides[SelfRegisterPath] = ov
	}
	// (#s2-3) password-grant brute force: same mechanism, per-IP budget for
	// the token endpoint.
	if ov, ok := oauthTokenRouteLimit(); ok {
		cfg.RouteOverrides[OAuthTokenPath] = ov
	}
	// User registration, the same mechanism.
	if ov, ok := userRegisterRouteLimit(); ok {
		cfg.RouteOverrides[UserRegisterPath] = ov
	}

	return cfg
}

// TenantPlanResolver resolves a tenant's service plan ("free"/"pro"/
// "enterprise") for tier selection. Implemented by the gateway main from
// the tenants table; the empty string means unknown (caller falls back).
type TenantPlanResolver interface {
	TenantPlan(tenantID string) string
}

// TenantBucketLimiter enforces per-tenant + IP token-bucket rate limits.
type TenantBucketLimiter struct {
	cfg          *BucketRateLimitConfig
	mu           sync.RWMutex
	buckets      map[string]*TokenBucket // key: tenantID:ip
	store        sysconfig.Store
	planResolver TenantPlanResolver // (#718 F2 R34)
	cleanupDone  chan struct{}
	cleanupOnce  sync.Once
}

// NewTenantBucketLimiter creates a new per-tenant bucket limiter.
func NewTenantBucketLimiter(cfg *BucketRateLimitConfig) *TenantBucketLimiter {
	if cfg == nil {
		cfg = DefaultBucketRateLimitConfig()
	}
	return &TenantBucketLimiter{
		cfg:     cfg,
		buckets: make(map[string]*TokenBucket),
	}
}

// SetSysconfigStore injects the system config store for hot-reloadable rate limits.
func (tbl *TenantBucketLimiter) SetSysconfigStore(store sysconfig.Store) {
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	tbl.store = store
}

// SetTenantPlanResolver injects the tenants.plan resolver (#718 F2 R34).
func (tbl *TenantBucketLimiter) SetTenantPlanResolver(pr TenantPlanResolver) {
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	tbl.planResolver = pr
}

// getBucket returns (or creates) the token bucket for the given key.
// When a sysconfig store is wired, new buckets use the current store values;
// existing buckets re-read them at most once per bucketCfgRecheckInterval
// (#1002 R77 - previously a bucket read sysconfig only at creation, so
// runtime limit changes never reached continuously-active keys: Allow()
// refreshes lastRefill on every call including 429-rejected retries, so
// throttled clients kept their stale bucket alive forever).
const bucketCfgRecheckInterval = 60 * time.Second

func (tbl *TenantBucketLimiter) getBucket(key string, tier string, r *http.Request) *TokenBucket {
	tbl.mu.RLock()
	if b, ok := tbl.buckets[key]; ok {
		tbl.mu.RUnlock()
		tbl.maybeRefreshBucketConfig(b, r)
		return b
	}
	tbl.mu.RUnlock()

	// Create new bucket
	maxTokens := tbl.cfg.DefaultMaxTokens
	refill := tbl.cfg.DefaultRefillPerSec
	if override, ok := tbl.cfg.TierOverrides[tier]; ok {
		maxTokens = override.MaxTokens
		refill = override.RefillPerSec
	}

	if tbl.store != nil && r != nil {
		// (#123 R51) consult sysconfig ONLY when a verified tenant is in the
		// context (stage-2, post-auth). The pre-auth stage previously fell
		// back to the literal "default" - tenant-custom limits never applied.
		// (#789 M2-residual R33) the comment said "verified" but the code used
		// the UNVERIFIED TenantIDFromRequest - anonymous requests could borrow
		// any tenant's (possibly looser) sysconfig limits. Gate on the
		// verified-tenant check the comment always claimed.
		if TenantVerifiedFromRequest(r) {
			tenantID, _ := TenantIDFromRequest(r)
			if tenantID != "" {
				sc := tbl.store.Get(tenantID)
				if sc.GatewayRateLimitTokens > 0 {
					maxTokens = sc.GatewayRateLimitTokens
				}
				if sc.GatewayRateLimitRefillPerSec > 0 {
					refill = sc.GatewayRateLimitRefillPerSec
				}
			}
		}
	}

	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	// Double-check after acquiring write lock
	if b, ok := tbl.buckets[key]; ok {
		return b
	}
	b := NewTokenBucket(maxTokens, refill)
	tbl.buckets[key] = b
	return b
}

// maybeRefreshBucketConfig re-reads the tenant's sysconfig limits when the
// bucket's cached configuration is stale (#1002 R77). Store reads are
// cache-backed (sync.Map in the store impl), so the amortized cost is one
// map hit per interval per key. Same verified-tenant gating as creation.
func (tbl *TenantBucketLimiter) maybeRefreshBucketConfig(b *TokenBucket, r *http.Request) {
	if tbl.store == nil || r == nil || b == nil {
		return
	}
	if !b.cfgCheckedDue(bucketCfgRecheckInterval) {
		return
	}
	// (#123 R51 / #789 M2-residual R33) only verified tenants may borrow
	// tenant-scoped sysconfig limits - same gate as the creation path.
	if !TenantVerifiedFromRequest(r) {
		b.UpdateParams(0, 0) // stamps cfgCheckedAt so anonymous keys do not spin
		return
	}
	tenantID, _ := TenantIDFromRequest(r)
	if tenantID == "" {
		b.UpdateParams(0, 0)
		return
	}
	sc := tbl.store.Get(tenantID)
	b.UpdateParams(sc.GatewayRateLimitTokens, sc.GatewayRateLimitRefillPerSec)
}

// bucketKey builds the composite key from tenant ID and client IP.
func bucketKey(tenantID, ip string) string {
	return tenantID + ":" + ip
}

// isInfraPath reports whether the path is gateway infrastructure that must
// never be rate-limited: health probes, readiness, metrics scrape, JWKS and
// docs. Kept in sync with the public-paths set in router/router.go:963.
// (#789 M1 R33) the old inline check exempted only the legacy /healthz.
func isInfraPath(p string) bool {
	switch {
	case p == "/healthz", strings.HasPrefix(p, "/healthz/"):
		return true
	case p == "/readyz", p == "/metrics", p == "/.well-known/jwks.json":
		return true
	case p == "/docs", p == "/openapi.json":
		return true
	}
	return false
}

// Middleware returns HTTP middleware that enforces token-bucket rate limits
// keyed by tenant_id + client IP.
func (tbl *TenantBucketLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// (#789 M1 R33) the exemption list had only the legacy /healthz -
		// the real infra endpoints (router.go:457-504: /healthz/live, ready,
		// deep, /readyz, /metrics, /.well-known/jwks.json) were all being
		// rate-limited under the anonymous bucket: aggressive probe pacing or
		// scrape bursts could 429 kubelet (restart loop) and blind Prometheus.
		if isInfraPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// (#831 R50) the raw tenant hint is spoofable (any authenticated-less
		// request can mint a fresh random X-Tenant-ID uuid) - keying the
		// bucket on it let each brute-force login attempt land in a BRAND
		// NEW bucket, defeating pre-auth rate limiting entirely. Only a
		// VERIFIED tenant (set after JWT validation) narrows the key;
		// everything else shares one anonymous bucket per IP. Third
		// minting-family fix after #123 R51 (X-Real-IP) and #789 R33
		// (sysconfig borrow).
		tenantID := "anonymous"
		if TenantVerifiedFromRequest(r) {
			if tid, _ := TenantIDFromRequest(r); tid != "" {
				tenantID = tid
			}
		}

		ip := ClientIP(r)

		// (#MEDIUM-2) exact-path route override: its own per-IP bucket with a
		// strict budget, independent of the anonymous/tenant bucket below.
		if ov, ok := tbl.cfg.RouteOverrides[r.URL.Path]; ok {
			tbl.serveRouteLimited(w, r, next, "route:"+r.URL.Path, ip, ov)
			return
		}

		tier := string(TierFromContext(r.Context()))
		if tier == "" {
			tier = "free"
		}

		key := bucketKey(tenantID, ip)
		bucket := tbl.getBucket(key, tier, r)

		if !bucket.Allow() {
			retryAfter := bucket.RetryAfter()
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%.0f", bucket.MaxTokens()))
			w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%.0f", bucket.Tokens()))
			w.Header().Set("X-RateLimit-Tier", tier)
			// (#460 R256 sa-161) -> WriteError family: same nested shape plus
			// request_id; retry_after remains available via the header above.
			WriteError(w, r, http.StatusTooManyRequests, "resource_exhausted", "too many requests")
			return
		}

		w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%.0f", bucket.MaxTokens()))
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%.0f", bucket.Tokens()))
		next.ServeHTTP(w, r)
	})
}

// serveRouteLimited enforces a per-route bucket for the given client IP.
// One token per request from "<prefix>:<ip>"; exhaustion answers 429 with
// the same headers as the generic limiter.
func (tbl *TenantBucketLimiter) serveRouteLimited(w http.ResponseWriter, r *http.Request, next http.Handler, prefix, ip string, ov BucketTierConfig) {
	key := prefix + ":" + ip
	tbl.mu.Lock()
	bucket, ok := tbl.buckets[key]
	if !ok {
		bucket = NewTokenBucket(ov.MaxTokens, ov.RefillPerSec)
		tbl.buckets[key] = bucket
	}
	tbl.mu.Unlock()

	if !bucket.Allow() {
		w.Header().Set("Retry-After", strconv.Itoa(bucket.RetryAfter()))
		w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%.0f", bucket.MaxTokens()))
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%.0f", bucket.Tokens()))
		WriteError(w, r, http.StatusTooManyRequests, "resource_exhausted", "too many requests")
		return
	}
	next.ServeHTTP(w, r)
}

// TenantMiddleware is the stage-2, POST-AUTH rate limiter (#123 R51): it
// runs inside the auth chain after JWTAuth/APIKeyAuth, so the tenant and
// user keys come from VERIFIED claims, not from the spoofable X-Tenant-ID
// header that TenantResolver falls back to. Per-tenant sysconfig limits
// apply here. Anonymous requests (no verified tenant) pass through - the
// pre-auth IP limiter covers them.
func (tbl *TenantBucketLimiter) TenantMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, _ := TenantIDFromRequest(r)
		if tenantID == "" {
			next.ServeHTTP(w, r)
			return
		}
		userKey := ClientIP(r)
		if uid, ok := UserIDFromRequest(r); ok {
			userKey = uid.String()
		}
		tier := string(TierFromContext(r.Context()))
		if tier == "" {
			tier = "free"
			// (#718 F2 R34) WithTier had zero non-test callers, so every
			// authenticated request was clamped to the free burst - pro and
			// enterprise overrides in TierOverrides were structurally
			// unreachable. Resolve the plan from the tenants table (cached in
			// the resolver) for VERIFIED tenants only: an unverified
			// X-Tenant-ID must not borrow a paid tier's limits (same gate as
			// the sysconfig consult below).
			if tbl.planResolver != nil && TenantVerifiedFromRequest(r) {
				switch plan := tbl.planResolver.TenantPlan(tenantID); plan {
				case string(TierPro):
					tier = string(TierPro)
				case string(TierEnterprise):
					tier = string(TierEnterprise)
				}
			}
		}
		key := bucketKey("t:"+tenantID, userKey)
		bucket := tbl.getBucket(key, tier, r)
		if !bucket.Allow() {
			w.Header().Set("Retry-After", "60")
			// (#460 R256 sa-161) empty-body 429 -> WriteError (body + code +
			// request_id; the stage-2 tenant limiter previously wrote
			// nothing at all).
			WriteError(w, r, http.StatusTooManyRequests, "resource_exhausted", "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ClientIP extracts the real client IP from common proxy headers.
//
// (#123 R51) SECURITY: proxy headers are only honored when the TCP peer
// (RemoteAddr) is a trusted proxy. Previously X-Real-IP (and the rightmost
// XFF entry) were read raw - a client rotating X-Real-IP minted a fresh
// rate-limit bucket per request, making the token bucket a no-op for
// login brute-force and SCIM spam.
func ClientIP(r *http.Request) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	if isTrustedProxy(host) {
		// Check X-Forwarded-For: use the RIGHTMOST entry (added by the last trusted proxy).
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				ip := strings.TrimSpace(parts[i])
				if ip != "" {
					return ip
				}
			}
		}
		// Check X-Real-IP
		if xri := r.Header.Get("X-Real-IP"); xri != "" {
			return xri
		}
	}
	return host
}

// Cleanup removes expired idle buckets (called periodically).
func (tbl *TenantBucketLimiter) Cleanup(maxAge time.Duration) {
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	cutoff := time.Now().Add(-maxAge)
	for k, b := range tbl.buckets {
		if b.lastActivity().Before(cutoff) {
			delete(tbl.buckets, k)
		}
	}
}

// StartCleanup launches a background goroutine that periodically removes
// expired idle buckets to prevent unbounded memory growth.
// Call StopCleanup to terminate the goroutine on graceful shutdown.
func (tbl *TenantBucketLimiter) StartCleanup(interval, maxAge time.Duration) {
	tbl.cleanupDone = make(chan struct{})
	go func() {
		defer func() {
			// (#484 P3 R277) this outer recover used to log-then-exit:
			// a panic OUTSIDE the per-tick net (e.g. ticker misuse)
			// silently killed the cleanup daemon forever - memory
			// growth returned with no trace beyond one log line.
			// Restart the loop instead of dying.
			if r := recover(); r != nil {
				slog.Error("token bucket cleanup panic (restarting)", "error", r)
				go tbl.StartCleanup(interval, maxAge)
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				// (#464 R258) per-tick recover: bucket eviction must
				// survive a panicking tick (OOM risk if the daemon dies).
				func() {
					defer func() {
						if r := recover(); r != nil {
							slog.Error("token bucket cleanup panic (tick skipped)", "error", r)
						}
					}()
					tbl.Cleanup(maxAge)
				}()
			case <-tbl.cleanupDone:
				return
			}
		}
	}()
}

// StopCleanup signals the cleanup goroutine to exit.
// Uses sync.Once to prevent double-close panic on concurrent calls.
func (tbl *TenantBucketLimiter) StopCleanup() {
	tbl.cleanupOnce.Do(func() {
		if tbl.cleanupDone != nil {
			close(tbl.cleanupDone)
		}
	})
}

// BucketCount returns the number of active buckets (for metrics/testing).
func (tbl *TenantBucketLimiter) BucketCount() int {
	tbl.mu.RLock()
	defer tbl.mu.RUnlock()
	return len(tbl.buckets)
}
