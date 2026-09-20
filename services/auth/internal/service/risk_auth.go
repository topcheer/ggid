package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RiskLevel represents the assessed risk of an authentication attempt.
type RiskLevel string

const (
	RiskLevelLow    RiskLevel = "low"
	RiskLevelMedium RiskLevel = "medium"
	RiskLevelHigh   RiskLevel = "high"
)

// RiskAssessment holds the result of evaluating an authentication attempt's risk.
type RiskAssessment struct {
	Level              RiskLevel `json:"level"`
	Score              int       `json:"score"` // 0-100, higher = riskier
	Reasons            []string  `json:"reasons,omitempty"`
	RequiresStepUp     bool      `json:"requires_step_up"`
	RequiresAdminAlert bool      `json:"requires_admin_alert,omitempty"`
}

// AssessLoginRisk evaluates the risk of a login attempt based on:
// - IP address (known/unknown, rate of failed attempts)
// - User agent (device fingerprint consistency)
// - Time of day (anomalous login hours)
// - Geographic considerations (via IP prefix changes)
// Returns a risk score and recommended actions.
func (s *AuthService) AssessLoginRisk(ctx context.Context, tenantID, userID uuid.UUID, ip, userAgent string) *RiskAssessment {
	assessment := &RiskAssessment{
		Level:   RiskLevelLow,
		Score:   0,
		Reasons: []string{},
	}

	// 1. Check for excessive failed attempts from this IP.
	ipFailKey := fmt.Sprintf("ggid:risk:ipfail:%s", ip)
	failCount, err := s.rateLimiter.rdb.Get(ctx, ipFailKey).Int()
	if err != nil && !errors.Is(err, redis.Nil) {
		// (R64 sa-127) Risk scoring leg degraded: real Redis error means the
		// IP-failure signal is invisible and the assessment stays Low
		// (step-up never triggers). Fail-open kept, signal added (#852/#307).
		slog.Warn("risk scoring degraded: IP failure-count leg skipped (Redis read failed)", "error", err, "ip", ip)
	}
	if err == nil && failCount > 0 {
		if failCount >= 5 {
			assessment.Score += 40
			assessment.Level = RiskLevelHigh
			assessment.Reasons = append(assessment.Reasons, fmt.Sprintf("%d failed attempts from IP %s", failCount, ip))
			assessment.RequiresStepUp = true
		} else if failCount >= 2 {
			assessment.Score += 20
			assessment.Level = RiskLevelMedium
			assessment.Reasons = append(assessment.Reasons, fmt.Sprintf("%d recent failed attempts from this IP", failCount))
			assessment.RequiresStepUp = true
		}
	}

	// 2. Check if IP is known (seen in previous successful logins).
	ipKnownKey := fmt.Sprintf("ggid:risk:knownip:%s:%s", userID, ip)
	_, err = s.rateLimiter.rdb.Get(ctx, ipKnownKey).Result()
	if err != nil {
		// Unknown IP — moderate risk.
		assessment.Score += 15
		assessment.Reasons = append(assessment.Reasons, "login from unrecognized IP address")
		if assessment.Level == RiskLevelLow {
			assessment.Level = RiskLevelMedium
		}
	}

	// 3. Check for anomalous login time (2 AM - 5 AM local).
	hour := time.Now().UTC().Hour()
	if hour >= 2 && hour <= 5 {
		assessment.Score += 10
		assessment.Reasons = append(assessment.Reasons, "login at anomalous hour (night)")
	}

	// 4. Check for rapid IP changes (user from different IPs in short window).
	if userAgent != "" {
		uaKey := fmt.Sprintf("ggid:risk:ua:%s", userID)
		storedUA, _ := s.rateLimiter.rdb.Get(ctx, uaKey).Result()
		if storedUA != "" && storedUA != userAgent {
			assessment.Score += 15
			assessment.Reasons = append(assessment.Reasons, "user agent changed since last login")
			if assessment.Level == RiskLevelLow {
				assessment.Level = RiskLevelMedium
			}
		}
		if storedUA == "" {
			_ = s.rateLimiter.rdb.Set(ctx, uaKey, userAgent, 24*time.Hour).Err()
		}
	}

	// 5. Check for brute-force patterns across users from same IP.
	bfKey := fmt.Sprintf("ggid:risk:bruteforce:%s", ip)
	multiUser, err := s.rateLimiter.rdb.Get(ctx, bfKey).Int()
	if err != nil && !errors.Is(err, redis.Nil) {
		// (R64 sa-127) Same degrade family as the ipfail leg above: real
		// error hides the brute-force pattern signal. Fail-open + signal.
		slog.Warn("risk scoring degraded: brute-force pattern leg skipped (Redis read failed)", "error", err, "ip", ip)
	}
	if err == nil && multiUser >= 3 {
		assessment.Score += 30
		assessment.Level = RiskLevelHigh
		assessment.Reasons = append(assessment.Reasons, fmt.Sprintf("brute-force pattern: %d different users attempted from same IP", multiUser))
		assessment.RequiresAdminAlert = true
		assessment.RequiresStepUp = true
	}

	// Cap score at 100.
	if assessment.Score > 100 {
		assessment.Score = 100
	}

	// Determine final level based on score if not already set.
	if assessment.Score >= 70 && assessment.Level != RiskLevelHigh {
		assessment.Level = RiskLevelHigh
		assessment.RequiresStepUp = true
	} else if assessment.Score >= 30 && assessment.Level == RiskLevelLow {
		assessment.Level = RiskLevelMedium
	}

	return assessment
}

// RecordSuccessfulLogin records a successful login for risk tracking.
// This updates known IP and user-agent patterns.
func (s *AuthService) RecordSuccessfulLogin(ctx context.Context, userID uuid.UUID, ip, userAgent string) {
	// Record known IP (30 day TTL).
	ipKnownKey := fmt.Sprintf("ggid:risk:knownip:%s:%s", userID, ip)
	_ = s.rateLimiter.rdb.Set(ctx, ipKnownKey, "1", 30*24*time.Hour).Err()

	// Record user agent.
	if userAgent != "" {
		uaKey := fmt.Sprintf("ggid:risk:ua:%s", userID)
		_ = s.rateLimiter.rdb.Set(ctx, uaKey, userAgent, 24*time.Hour).Err()
	}
}

// riskIncrScript (#193 R76) atomic INCR+EXPIRE for the ipfail counter - the
// old split Incr/Expire ignored the EXPIRE error, and one failure left the
// per-IP failure key without a TTL permanently.
var riskIncrScript = redis.NewScript(`
	local count = redis.call('INCR', KEYS[1])
	if count == 1 then
		redis.call('EXPIRE', KEYS[1], tonumber(ARGV[1]))
	end
	return count
`)

// riskSAddScript (#193 R76) atomic SADD+EXPIRE+SCARD for the brute-force
// user set - the old SAdd/Expire/SCard triple was three racing roundtrips.
var riskSAddScript = redis.NewScript(`
	redis.call('SADD', KEYS[1], ARGV[1])
	redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2]))
	return redis.call('SCARD', KEYS[1])
`)

// RecordFailedLoginAttempt records a failed login for risk tracking.
// Tracks per-IP failed attempt counts and multi-user brute-force detection.
func (s *AuthService) RecordFailedLoginAttempt(ctx context.Context, userID uuid.UUID, ip string) {
	// Increment IP failure counter.
	ipFailKey := fmt.Sprintf("ggid:risk:ipfail:%s", ip)
	_, _ = riskIncrScript.Run(ctx, s.rateLimiter.rdb, []string{ipFailKey}, int(time.Hour.Seconds())).Int64()

	// Track multi-user brute-force: add userID to set of attempted users from this IP.
	bfKey := fmt.Sprintf("ggid:risk:bruteforce:%s", ip)
	userSetKey := fmt.Sprintf("ggid:risk:bfusers:%s", ip)
	card, _ := riskSAddScript.Run(ctx, s.rateLimiter.rdb, []string{userSetKey}, userID.String(), int(time.Hour.Seconds())).Int64()
	if card >= 3 {
		s.rateLimiter.rdb.Set(ctx, bfKey, card, time.Hour)
	}
}

// BlockSuspiciousIP adds an IP to a temporary blocklist.
func (s *AuthService) BlockSuspiciousIP(ctx context.Context, ip string, duration time.Duration) {
	key := fmt.Sprintf("ggid:risk:blocked:%s", ip)
	_ = s.rateLimiter.rdb.Set(ctx, key, "1", duration).Err()
}

// IsIPBlocked checks if an IP is in the blocklist.
func (s *AuthService) IsIPBlocked(ctx context.Context, ip string) bool {
	key := fmt.Sprintf("ggid:risk:blocked:%s", ip)
	_, err := s.rateLimiter.rdb.Get(ctx, key).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		// (R64 sa-127) Real Redis error: the IP blocklist is silently OFF
		// for this check. Fail-open kept (fail-closed would block every
		// login during a Redis blip), signal added (#852/#307 pattern).
		slog.Warn("IP blocklist check degraded (Redis read failed - blocklist is bypassable this window)", "error", err, "ip", ip)
		return false
	}
	return err == nil
}

// Ensure strings import is used.
var _ = strings.TrimSpace
