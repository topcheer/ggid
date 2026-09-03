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
