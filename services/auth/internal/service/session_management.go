package service

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// SessionManagement provides advanced session features:
// - Concurrent session limits (max sessions per user)
// - Device fingerprint binding
// - Force logout (admin operation)
type SessionManagement struct {
	sessionService *SessionService
	config         *conf.Config
}

// NewSessionManagement creates a new SessionManagement helper.
func NewSessionManagement(sessionService *SessionService, cfg *conf.Config) *SessionManagement {
	return &SessionManagement{
		sessionService: sessionService,
		config:         cfg,
	}
}

// EnforceSessionLimit checks the number of active sessions for a user.
// If the limit is exceeded, the oldest sessions are revoked.
// This is called after creating a new session to maintain the limit.
func (sm *SessionManagement) EnforceSessionLimit(ctx context.Context, tenantID, userID uuid.UUID) error {
	if sm.config.SessionTimeout.MaxSessions <= 0 {
		return nil // unlimited
	}

	sessions, err := sm.sessionService.ListByUser(ctx, tenantID, userID)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	// Filter to only active (non-revoked, non-expired) sessions.
	var active []*domain.Session
	now := time.Now()
	for _, s := range sessions {
		if s.RevokedAt == nil && s.ExpiresAt.After(now) {
			active = append(active, s)
		}
	}

	// If within limit, nothing to do.
	if len(active) <= sm.config.SessionTimeout.MaxSessions {
		return nil
	}

	// Revoke oldest sessions that exceed the limit.
	// (#590 R30) sort once by CreatedAt instead of an O(excess*n) re-scan
	// per eviction on the login path; the first `excess` entries are the
	// oldest, identical to the old one-at-a-time selection.
	excess := len(active) - sm.config.SessionTimeout.MaxSessions
	if excess > 0 {
		sort.Slice(active, func(i, j int) bool {
			return active[i].CreatedAt.Before(active[j].CreatedAt)
		})
		for _, victim := range active[:excess] {
			// (#522 T5 R306) eviction failure was silently ignored while the
			// local slice still dropped the session - the user kept max+1 live
			// sessions with the cap failing silently. Log the divergence; the
			// local view keeps its behavior (the authoritative session stays
			// until it is actually revoked).
			if rerr := sm.sessionService.Revoke(ctx, victim.ID); rerr != nil {
				slog.Warn("MaxSessions eviction revoke failed - session stays live",
					"error", rerr, "session_id", victim.ID)
			}
		}
	}

	return nil
}

// BindDeviceFingerprint associates a device fingerprint with a session.
// This is stored in Redis and checked on subsequent requests.
func (sm *SessionManagement) BindDeviceFingerprint(ctx context.Context, sessionID uuid.UUID, fingerprint string) error {
	// Delegated to AuthService.BindFingerprintToSession which has Redis access.
	return nil
}

// ForceLogout revokes all sessions for a user immediately.
// This is an admin operation — typically used when a user is compromised
// or when an admin forces logout.
func (sm *SessionManagement) ForceLogout(ctx context.Context, tenantID, userID uuid.UUID, exceptSessionID uuid.UUID) (int, error) {
	sessions, err := sm.sessionService.ListByUser(ctx, tenantID, userID)
	if err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}

	now := time.Now()
	count := 0
	for _, s := range sessions {
		// Skip the current session if specified.
		if exceptSessionID != uuid.Nil && s.ID == exceptSessionID {
			continue
		}
		// Skip already-revoked sessions.
		if s.RevokedAt != nil {
			continue
		}
		// Skip expired sessions.
		if !s.ExpiresAt.After(now) {
			continue
		}
		if err := sm.sessionService.Revoke(ctx, s.ID); err != nil {
			continue
		}
		count++
	}

	return count, nil
}

// GenerateDeviceFingerprint creates a device fingerprint from user agent and IP.
// This is a simple hash-based fingerprint — production would use more signals.
func GenerateDeviceFingerprint(userAgent, ip string) string {
	raw := fmt.Sprintf("%s:%s", userAgent, ip)
	return hashToken(raw)
}

// BindFingerprintToSession stores the fingerprint in Redis via the AuthService's rateLimiter.
func (s *AuthService) BindFingerprintToSession(ctx context.Context, sessionID uuid.UUID, fingerprint string) error {
	key := fmt.Sprintf("ggid:session_fp:%s", sessionID)
	return s.rateLimiter.rdb.Set(ctx, key, fingerprint, 24*time.Hour).Err()
}

// VerifySessionFingerprint checks if the session's fingerprint matches.
// Returns true if the fingerprint matches or if no fingerprint is bound.
// SECURITY (#206 R80): only a genuinely unbound session (redis.Nil) may
// pass. Any other Redis error (down, timeout, wrong db) fails CLOSED - the
// old any-error-allows contract would disable fingerprint binding entirely
// during a Redis outage once this primitive is wired at the gateway
// (session-management-design.md Phase 4).
func (s *AuthService) VerifySessionFingerprint(ctx context.Context, sessionID uuid.UUID, fingerprint string) bool {
	key := fmt.Sprintf("ggid:session_fp:%s", sessionID)
	stored, err := s.rateLimiter.rdb.Get(ctx, key).Result()
	if err != nil {
		if stderrors.Is(err, redis.Nil) {
			return true // no fingerprint bound — allow
		}
		return false // infrastructure error — fail closed
	}
	return stored == fingerprint
}

// ForceLogout is the AuthService method that revokes all sessions for a user.
// Returns the number of sessions revoked.
func (s *AuthService) ForceLogout(ctx context.Context, tenantID, userID uuid.UUID, exceptSessionID uuid.UUID) (int, error) {
	sessions, err := s.sessionService.ListByUser(ctx, tenantID, userID)
	if err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}

	now := time.Now()
	count := 0
	failed := 0
	// (#s2 F2c / pentest 2026-12-01) sessions whose DB rows + refresh tokens
	// were actually revoked in this call. The gateway honors ONLY the Redis
	// JTI blocklist + revoked-before watermark (it never queries the
	// sessions table), so without step 3 below every access token of a
	// force-logged-out user stayed valid until natural exp - verified live:
	// a force-logged-out token still answered /me with 200.
	var revoked []*domain.Session
	for _, sess := range sessions {
		if exceptSessionID != uuid.Nil && sess.ID == exceptSessionID {
			continue
		}
		if sess.RevokedAt != nil {
			continue
		}
		if !sess.ExpiresAt.After(now) {
			continue
		}
		if err := s.sessionService.Revoke(ctx, sess.ID); err != nil {
			// (#205 R80) a failed revocation must not be silently skipped:
			// this is the admin incident-containment path - the caller
			// needs to know containment is incomplete.
			slog.Error("force_logout: session revoke failed - session SURVIVES the force logout",
				"session_id", sess.ID, "error", err)
			failed++
			continue
		}
		// Also revoke refresh tokens for this session. (#205 R80) If this
		// fails the session row is revoked but the refresh tokens live on -
		// count it as a failure so the response and audit event say so.
		if err := s.tokenService.RevokeAllForSession(ctx, sess.ID); err != nil {
			slog.Error("force_logout: refresh token revocation failed - tokens SURVIVE the session revoke",
				"session_id", sess.ID, "error", err)
			failed++
			continue
		}
		count++
		revoked = append(revoked, sess)
	}

	// 3. (#s2 F2c) Kill the ALREADY-ISSUED access tokens of the revoked
	// sessions at the gateway. Two modes:
	//   - no exemption: a per-user revoked-before watermark (same mechanism
	//     as LogoutAll #957 R58 / SessionRevocationManager #120 R50) - any
	//     token with iat <= now is rejected, including jtis that never
	//     persisted (grant_password.go fail-open INSERT).
	//   - except_session_id ("log out my other devices"): the watermark would
	//     also kill the kept session's token, so revoke the other sessions'
	//     jtis individually (score = token exp).
	if len(revoked) > 0 && s.jtiBlocklist != nil {
		if exceptSessionID == uuid.Nil {
			wmTTL := 24 * time.Hour
			if err := s.jtiBlocklist.SetRevokedBefore(ctx, tenantID.String(), userID.String(), now.UTC(), wmTTL); err != nil {
				slog.Error("force_logout: revoked-before watermark write failed - access token(s) SURVIVE until exp",
					"tenant_id", tenantID, "user_id", userID, "error", err)
				failed++
			}
		} else {
			var pending []string
			for _, sess := range revoked {
				if sess.JTI == "" || !sess.TokenExp.After(now) {
					if sess.JTI == "" {
						slog.Warn("force_logout: revoked session has no persisted jti - its access token survives until exp",
							"session_id", sess.ID, "token_exp", sess.TokenExp)
					}
					continue
				}
				pending = append(pending, sess.JTI)
			}
			// All listed sessions share the same access-token TTL; use the
			// furthest exp so no jti falls out of the ZSET early.
			latest := now
			for _, sess := range revoked {
				if sess.TokenExp.After(latest) {
					latest = sess.TokenExp
				}
			}
			if err := s.jtiBlocklist.RevokeAll(ctx, pending, latest); err != nil {
				slog.Error("force_logout: jti blocklist write failed - access token(s) SURVIVE until exp",
					"tenant_id", tenantID, "user_id", userID, "count", len(pending), "error", err)
				failed++
			}
			// Pentest 2026-12-01 (S2-2): also sweep each revoked session's
			// registry so rotated-away tokens die (the loop above only covers
			// the persisted current jti per session).
			for _, sess := range revoked {
				if _, err := s.jtiBlocklist.RevokeSessionJTIs(ctx, sess.ID.String()); err != nil {
					slog.Warn("force_logout: session jti registry sweep failed - rotated access tokens of the session survive until exp",
						"session_id", sess.ID, "error", err)
				}
			}
		}
	}

	if failed > 0 {
		return count, fmt.Errorf("force logout incomplete: revoked %d session(s), %d revocation(s) failed - see logs", count, failed)
	}
	return count, nil
}

// EnforceSessionLimit checks and enforces the concurrent session limit for a user.
// If the user exceeds MaxSessions, oldest sessions are revoked.
func (s *AuthService) EnforceSessionLimit(ctx context.Context, tenantID, userID uuid.UUID) error {
	if s.cfg.SessionTimeout.MaxSessions <= 0 {
		return nil
	}

	sessions, err := s.sessionService.ListByUser(ctx, tenantID, userID)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	// Filter to active sessions.
	var active []*domain.Session
	for _, sess := range sessions {
		if sess.RevokedAt == nil && sess.ExpiresAt.After(time.Now()) {
			active = append(active, sess)
		}
	}

	if len(active) <= s.cfg.SessionTimeout.MaxSessions {
		return nil
	}

	// Revoke oldest sessions exceeding the limit (#590 R30: sort once
	// instead of O(excess*n) re-scans on the login path).
	excess := len(active) - s.cfg.SessionTimeout.MaxSessions
	if excess > 0 {
		sort.Slice(active, func(i, j int) bool {
			return active[i].CreatedAt.Before(active[j].CreatedAt)
		})
		for _, victim := range active[:excess] {
			// (#205 R80) MaxSessions enforcement is a security policy -
			// failures must surface, not silently void the limit.
			if err := s.sessionService.Revoke(ctx, victim.ID); err != nil {
				slog.Error("enforce_session_limit: session revoke failed - limit NOT enforced",
					"session_id", victim.ID, "error", err)
			} else if err := s.tokenService.RevokeAllForSession(ctx, victim.ID); err != nil {
				slog.Error("enforce_session_limit: refresh token revocation failed",
					"session_id", victim.ID, "error", err)
			}
		}
	}

	return nil
}

// Suppress unused import warning.
var _ = crypto.GenerateRandomToken
