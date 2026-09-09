package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// LoginAttempt records a single login attempt.
type LoginAttempt struct {
	ID            string    `json:"id"`
	Username      string    `json:"username"`
	IPAddress     string    `json:"ip_address"`
	UserAgent     string    `json:"user_agent"`
	Timestamp     time.Time `json:"timestamp"`
	Success       bool      `json:"success"`
	FailureReason string    `json:"failure_reason,omitempty"`
	// TenantID (#453 R240): entries are keyed by username only (globally
	// unique keys in Redis), so the tenant predicate lives INSIDE the entry
	// and is enforced by readers - legacy entries unmarshal to "" and are
	// visible to platform admins only until the 30-day TTL ages them out.
	TenantID string `json:"tenant_id,omitempty"`
}

const (
	loginAttemptMaxRecords = 100                 // keep last 100 per user
	loginAttemptTTL        = 30 * 24 * time.Hour // 30 days
)

// RecordLoginAttempt logs a login attempt to Redis (sorted set by timestamp).
// It stores the most recent N attempts per user. tenantID is written INSIDE
// the entry (#453); userID, when non-empty (the success path knows it),
// mirrors the entry under the user-id key so velocity reads by UUID are not
// a permanently empty key space.
func (s *AuthService) RecordLoginAttempt(ctx context.Context, tenantID, userID, username, ip, userAgent string, success bool, failureReason string) {
	key := fmt.Sprintf("ggid:login_attempts:%s", username)

	attempt := LoginAttempt{
		ID:            fmt.Sprintf("%d", time.Now().UnixNano()),
		Username:      username,
		IPAddress:     ip,
		UserAgent:     userAgent,
		Timestamp:     time.Now(),
		Success:       success,
		FailureReason: failureReason,
		TenantID:      tenantID,
	}

	data, err := json.Marshal(attempt)
	if err != nil {
		return
	}

	score := float64(time.Now().UnixNano())
	pipe := s.rateLimiter.rdb.Pipeline()
	pipe.ZAdd(ctx, key, redis.Z{Score: score, Member: string(data)})
	// Keep only the most recent N records.
	pipe.ZRemRangeByRank(ctx, key, 0, int64(-loginAttemptMaxRecords-1))
	pipe.Expire(ctx, key, loginAttemptTTL)
	if userID != "" {
		userKey := fmt.Sprintf("ggid:login_attempts:%s", userID)
		pipe.ZAdd(ctx, userKey, redis.Z{Score: score, Member: string(data)})
		pipe.ZRemRangeByRank(ctx, userKey, 0, int64(-loginAttemptMaxRecords-1))
		pipe.Expire(ctx, userKey, loginAttemptTTL)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		// (#452-adjacent R244 sa-124) fire-and-forget writers elsewhere in
		// this package still surface pipeline errors (auth_service.go:946,
		// ratelimit_service.go:30); a fully silent Exec here hid Redis
		// outages that silently emptied the login-attempt audit trail.
		slog.Error("login_attempt: record pipeline failed", "error", err)
	}
}

// GetLoginAttempts retrieves login attempts for a user (most recent first).
func (s *AuthService) GetLoginAttempts(ctx context.Context, username string, limit int) ([]LoginAttempt, error) {
	if limit <= 0 || limit > loginAttemptMaxRecords {
		limit = 50
	}

	key := fmt.Sprintf("ggid:login_attempts:%s", username)
	results, err := s.rateLimiter.rdb.ZRevRange(ctx, key, 0, int64(limit-1)).Result() //nolint:staticcheck // SA1019: ZRevRange deprecated but functional
	if err != nil {
		return nil, err
	}

	attempts := make([]LoginAttempt, 0, len(results))
	for _, data := range results {
		var a LoginAttempt
		if err := json.Unmarshal([]byte(data), &a); err == nil {
			attempts = append(attempts, a)
		}
	}
	return attempts, nil
}
