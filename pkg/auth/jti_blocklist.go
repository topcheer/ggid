// Package auth provides shared authentication utilities.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const revokedJTIKey = "ggid:revoked_jti"

// JTIBlocklist manages revoked JWT jti values using a Redis ZSET.
// Score is the JWT expiry timestamp; entries are auto-expired via periodic cleanup.
type JTIBlocklist struct {
	rdb      *redis.Client
	stopOnce sync.Once
	done     chan struct{}
}

// NewJTIBlocklist creates a Redis-backed JTI blocklist.
// Starts a background goroutine that runs CleanupExpired every 5 minutes
// to prevent the Redis ZSET from growing without bound.
func NewJTIBlocklist(rdb *redis.Client) *JTIBlocklist {
	b := &JTIBlocklist{rdb: rdb, done: make(chan struct{})}
	if rdb != nil {
		go b.cleanupLoop()
	}
	return b
}

// Stop terminates the background cleanup goroutine.
func (b *JTIBlocklist) Stop() {
	b.stopOnce.Do(func() { close(b.done) })
}

func (b *JTIBlocklist) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := b.CleanupExpired(ctx); err != nil {
				log.Printf("jti blocklist: periodic cleanup error: %v", err)
			}
			cancel()
		}
	}
}

// Revoke adds a jti to the blocklist with TTL = JWT expiry.
func (b *JTIBlocklist) Revoke(ctx context.Context, jti string, jwtExp time.Time) error {
	if b.rdb == nil {
		return nil // dev mode - no-op
	}
	score := float64(jwtExp.Unix())
	if err := b.rdb.ZAdd(ctx, revokedJTIKey, redis.Z{Score: score, Member: jti}).Err(); err != nil {
		return fmt.Errorf("jti blocklist revoke: %w", err)
	}
	return nil
}

// RevokeAll revokes multiple jtis in a single pipeline.
func (b *JTIBlocklist) RevokeAll(ctx context.Context, jtis []string, jwtExp time.Time) error {
	if b.rdb == nil || len(jtis) == 0 {
		return nil
	}
	pipe := b.rdb.Pipeline()
	score := float64(jwtExp.Unix())
	for _, jti := range jtis {
		pipe.ZAdd(ctx, revokedJTIKey, redis.Z{Score: score, Member: jti})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("jti blocklist revoke all: %w", err)
	}
	return nil
}

// sessionJTIKeyPrefix namespaces the per-session jti registry. sessions.jti only
// ever holds the LATEST access token of a session; every refresh rotation
// replaces it, so a logout that blocklists "the session jti" leaves the
// rotated-away, still-valid access tokens of the same session usable until
// they expire (pentest 2026-12-01, S2-2). The registry is a ZSET keyed by
// session (score = token exp) so a revocation can blocklist every token the
// session ever minted with each token's own expiry.
const sessionJTIKeyPrefix = "ggid:sess_jti:"

// sessionJTIRegistryTTL bounds the registry key. Every TrackSessionJTI call
// re-arms it, so the key lives as long as the session keeps rotating tokens.
const sessionJTIRegistryTTL = 30 * 24 * time.Hour

// SessionJTIStore is the Redis subset the per-session jti registry needs.
// *redis.Client satisfies it. Services whose Redis wiring goes through an
// adapter (oauth) pass the raw client here via SetJTIRegistry.
type SessionJTIStore interface {
	ZAdd(ctx context.Context, key string, members ...redis.Z) *redis.IntCmd
	ZRangeWithScores(ctx context.Context, key string, start, stop int64) *redis.ZSliceCmd
	Expire(ctx context.Context, key string, expiration time.Duration) *redis.BoolCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
}

// TrackSessionJTI records that `jti` was minted by `sessionID`. Best-effort
// on the login path: a failure here only means an earlier token of the same
// session would survive a logout blocklist until exp (callers log loudly).
func TrackSessionJTI(ctx context.Context, st SessionJTIStore, sessionID, jti string, exp time.Time) error {
	if st == nil || sessionID == "" || jti == "" {
		return nil
	}
	key := sessionJTIKeyPrefix + sessionID
	if err := st.ZAdd(ctx, key, redis.Z{Score: float64(exp.Unix()), Member: jti}).Err(); err != nil {
		return fmt.Errorf("session jti registry zadd: %w", err)
	}
	if err := st.Expire(ctx, key, sessionJTIRegistryTTL).Err(); err != nil {
		return fmt.Errorf("session jti registry expire: %w", err)
	}
	return nil
}

// RevokeSessionJTIs blocklists every jti the session minted (each with its own
// exp) and drops the registry key. Returns the number of jtis processed.
// Expired members are counted but not re-added to the blocklist.
func RevokeSessionJTIs(ctx context.Context, st SessionJTIStore, sessionID string) (int, error) {
	if st == nil || sessionID == "" {
		return 0, nil
	}
	key := sessionJTIKeyPrefix + sessionID
	members, err := st.ZRangeWithScores(ctx, key, 0, -1).Result()
	if err != nil {
		return 0, fmt.Errorf("session jti registry read: %w", err)
	}
	n := 0
	for _, z := range members {
		jti, _ := z.Member.(string)
		if jti == "" {
			continue
		}
		n++
		if !time.Unix(int64(z.Score), 0).After(time.Now()) {
			continue // already expired - nothing to block
		}
		if err := st.ZAdd(ctx, revokedJTIKey, redis.Z{Score: z.Score, Member: jti}).Err(); err != nil {
			return n, fmt.Errorf("session jti blocklist: %w", err)
		}
	}
	if err := st.Del(ctx, key).Err(); err != nil {
		return n, fmt.Errorf("session jti registry delete: %w", err)
	}
	return n, nil
}

// TrackSessionJTI records a session-minted access-token jti in the per-session
// registry (see the package-level function).
func (b *JTIBlocklist) TrackSessionJTI(ctx context.Context, sessionID, jti string, exp time.Time) error {
	if b == nil || b.rdb == nil {
		return nil
	}
	return TrackSessionJTI(ctx, b.rdb, sessionID, jti, exp)
}

// RevokeSessionJTIs blocklists every jti the session ever minted and drops the
// registry key (see the package-level function).
func (b *JTIBlocklist) RevokeSessionJTIs(ctx context.Context, sessionID string) (int, error) {
	if b == nil || b.rdb == nil {
		return 0, nil
	}
	return RevokeSessionJTIs(ctx, b.rdb, sessionID)
}

// SetRevokedBefore records a revocation watermark for a user: any token
// issued at or before t is considered revoked even if its JTI was never
// enumerated (the RevokeUser TOCTOU - a login minting a token between the
// JTI enumeration and the blanket DB revoke escaped the ZSET blocklist).
func (b *JTIBlocklist) SetRevokedBefore(ctx context.Context, tenantID, userID string, t time.Time, ttl time.Duration) error {
	if b.rdb == nil {
		return nil // dev mode - no-op
	}
	key := fmt.Sprintf("ggid:revoked_before:%s:%s", tenantID, userID)
	if err := b.rdb.Set(ctx, key, t.Unix(), ttl).Err(); err != nil {
		return fmt.Errorf("revoked-before watermark set: %w", err)
	}
	return nil
}

// RevokedBefore returns the recorded watermark, if any.
// SECURITY (#238 R95): fail-closed on Redis errors, aligned with IsRevoked -
// a missing key is "no watermark" (redis.Nil => ok=false, err=nil), but a
// real Redis failure is surfaced as err so callers can refuse the request.
// Previously every Get error was treated as "no watermark", silently
// disabling the CAE revocation layer for ALL tokens during Redis outages.
func (b *JTIBlocklist) RevokedBefore(ctx context.Context, tenantID, userID string) (time.Time, bool, error) {
	if b.rdb == nil {
		return time.Time{}, false, nil
	}
	key := fmt.Sprintf("ggid:revoked_before:%s:%s", tenantID, userID)
	v, err := b.rdb.Get(ctx, key).Int64()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return time.Time{}, false, nil // no watermark recorded
		}
		log.Printf("jti blocklist: watermark redis error, fail-closed: %v", err)
		return time.Time{}, false, fmt.Errorf("revoked-before watermark get: %w", err)
	}
	return time.Unix(v, 0).UTC(), true, nil
}

// CheckCAE combines the per-user revocation watermark (GET) and the jti
// membership check (ZScore) into ONE pipelined Redis round trip. The two
// are independent, and the gateway previously issued them serially on
// 100% of authenticated traffic (R145 ledger: two RTTs on the hot path).
// Fail-closed semantics are identical to calling RevokedBefore and
// IsRevoked separately: any non-Nil Redis error surfaces as err so the
// caller rejects the request (#238 R95).
func (b *JTIBlocklist) CheckCAE(ctx context.Context, tenantID, userID, jti string) (wm time.Time, wmOK bool, jtiRevoked bool, err error) {
	if b.rdb == nil {
		return time.Time{}, false, false, nil // no Redis configured - rely on JWT expiry only
	}
	wmKey := fmt.Sprintf("ggid:revoked_before:%s:%s", tenantID, userID)
	pipe := b.rdb.Pipeline()
	getCmd := pipe.Get(ctx, wmKey)
	var zCmd *redis.FloatCmd
	if jti != "" {
		zCmd = pipe.ZScore(ctx, revokedJTIKey, jti)
	}
	if _, execErr := pipe.Exec(ctx); execErr != nil && !errors.Is(execErr, redis.Nil) {
		log.Printf("jti blocklist: pipelined CAE redis error, fail-closed: %v", execErr)
		return time.Time{}, false, false, fmt.Errorf("pipelined CAE check: %w", execErr)
	}
	if v, gerr := getCmd.Int64(); gerr == nil {
		wm = time.Unix(v, 0).UTC()
		wmOK = true
	} else if !errors.Is(gerr, redis.Nil) {
		log.Printf("jti blocklist: watermark redis error, fail-closed: %v", gerr)
		return time.Time{}, false, false, fmt.Errorf("revoked-before watermark get: %w", gerr)
	}
	if zCmd != nil {
		if score, zerr := zCmd.Result(); zerr == nil {
			jtiRevoked = score > 0
		} else if !errors.Is(zerr, redis.Nil) {
			log.Printf("jti blocklist: redis error, fail-closed (treating as revoked): %v", zerr)
			return time.Time{}, false, true, fmt.Errorf("jti zscore: %w", zerr)
		}
	}
	return wm, wmOK, jtiRevoked, nil
}

// IsRevoked checks if a jti is in the blocklist. O(1), ~0.3ms.
// SECURITY: fail-closed on Redis errors - if we can't check the blocklist,
// we assume the token is revoked rather than allowing a potentially
// revoked token through during Redis outages.
func (b *JTIBlocklist) IsRevoked(ctx context.Context, jti string) bool {
	if b.rdb == nil || jti == "" {
		return false // no Redis configured - rely on JWT expiry only
	}
	score, err := b.rdb.ZScore(ctx, revokedJTIKey, jti).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			// Key doesn't exist - token is NOT revoked
			return false
		}
		// Redis error - fail-closed: treat as potentially revoked
		log.Printf("jti blocklist: redis error, fail-closed (treating as revoked): %v", err)
		return true
	}
	return score > 0
}

// CleanupExpired removes entries with score < current time.
// Should be called periodically (e.g., every 5 minutes).
func (b *JTIBlocklist) CleanupExpired(ctx context.Context) error {
	if b.rdb == nil {
		return nil
	}
	now := float64(time.Now().Unix())
	return b.rdb.ZRemRangeByScore(ctx, revokedJTIKey, "-inf", fmt.Sprintf("%.0f", now)).Err()
}
