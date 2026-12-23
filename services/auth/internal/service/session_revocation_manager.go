package service

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ggid/ggid/pkg/audit"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RevocationResult summarizes a user-wide session revocation operation.
type RevocationResult struct {
	SessionsRevoked int      `json:"sessions_revoked"`
	JTIsBlocked     int      `json:"jtis_blocked"`
	RefreshRevoked  int      `json:"refresh_tokens_revoked"`
	BlockedJTIs     []string `json:"blocked_jtis,omitempty"`
}

// SessionRevocationManager orchestrates full user session revocation for CAE Phase 2.
//
// When a user's sessions must be terminated (e.g. brute-force detection, admin action,
// or ITDR → CAE linkage), RevokeUser performs a multi-layer revocation:
//
//  1. DB: mark all active sessions as revoked (sessions.revoked_at = NOW())
//  2. Redis ZSET: add each session's jti to the revoked_jti blocklist with token_exp as score
//  3. Redis DEL: remove refresh-token cache keys (forces DB lookup, which will reject)
//  4. DB: revoke all refresh tokens for the user
//  5. NATS: publish audit event (session.revoke)
//
// The gateway's CAECheck middleware reads the Redis ZSET on every request (~0.3ms),
// so revoked access tokens are rejected in real-time without waiting for expiry.
type SessionRevocationManager struct {
	sessionRepo    SessionRepo
	refreshRepo    RefreshTokenRepo
	jtiBlocklist   *ggidauth.JTIBlocklist
	rdb            *redis.Client
	auditPublisher *audit.Publisher
}

// NewSessionRevocationManager creates a revocation manager.
func NewSessionRevocationManager(
	sessionRepo SessionRepo,
	refreshRepo RefreshTokenRepo,
	jtiBlocklist *ggidauth.JTIBlocklist,
	rdb *redis.Client,
	auditPublisher *audit.Publisher,
) *SessionRevocationManager {
	return &SessionRevocationManager{
		sessionRepo:    sessionRepo,
		refreshRepo:    refreshRepo,
		jtiBlocklist:   jtiBlocklist,
		rdb:            rdb,
		auditPublisher: auditPublisher,
	}
}

// RevokeUser revokes all sessions, access tokens, and refresh tokens for a user.
// This is the core CAE Phase 2 operation.
//
// The reason parameter is included in audit events for traceability.
func (m *SessionRevocationManager) RevokeUser(ctx context.Context, tenantID, userID uuid.UUID, reason string) (*RevocationResult, error) {
	result := &RevocationResult{}

	// 1. Query active JTIs before revoking (so we can blocklist them in Redis).
	jtis, err := m.sessionRepo.ListActiveJTIForUser(ctx, tenantID, userID)
	if err != nil {
		slog.Warn("SessionRevocationManager: failed to list active JTIs",
			"tenant_id", tenantID, "user_id", userID, "error", err)
		// Continue — DB revocation still works even if JTI query fails.
	}

	// 2. Add JTIs to Redis blocklist (gateway CAECheck will reject these tokens).
	blockedJTIs := make([]string, 0, len(jtis))
	for _, j := range jtis {
		if j.JTI == "" {
			continue
		}
		exp := j.TokenExp
		if exp.IsZero() || exp.Before(time.Now()) {
			exp = time.Now().Add(15 * time.Minute) // fallback: block for 15 min
		}
		if err := m.jtiBlocklist.Revoke(ctx, j.JTI, exp); err != nil {
			slog.Warn("SessionRevocationManager: failed to blocklist JTI",
				"jti", j.JTI, "error", err)
			continue
		}
		blockedJTIs = append(blockedJTIs, j.JTI)
	}
	// 2b. Sweep each session's jti registry: ListActiveJTIForUser only carries
	// the CURRENT token per session; rotated-away tokens live in the registry.
	if m.jtiBlocklist != nil {
		for _, j := range jtis {
			if j.SessionID == uuid.Nil {
				continue
			}
			if _, err := m.jtiBlocklist.RevokeSessionJTIs(ctx, j.SessionID.String()); err != nil {
				slog.Warn("SessionRevocationManager: session jti registry sweep failed",
					"session_id", j.SessionID, "error", err)
			}
		}
	}

	result.JTIsBlocked = len(blockedJTIs)
	result.BlockedJTIs = blockedJTIs

	// 3. Revoke all sessions in DB (RevokeAllForUser with exceptID=uuid.Nil = revoke ALL).
	sessionsErr := m.sessionRepo.RevokeAllForUser(ctx, tenantID, userID, uuid.Nil)
	if sessionsErr != nil {
		slog.Error("SessionRevocationManager: failed to revoke sessions in DB",
			"tenant_id", tenantID, "user_id", userID, "error", sessionsErr)
		// (#187 R74) keep going - partial revocation is still worth attempting -
		// but the count now reflects reality (0 on failure) instead of claiming
		// the pre-revoke enumeration size as revoked.
	}
	if sessionsErr == nil {
		result.SessionsRevoked = len(jtis)
	}

	// 3b. (#120 R50) Watermark: tokens minted between step 1's enumeration
	// and step 3's blanket DB revoke were DB-revoked but never ZSET-listed
	// - they escaped the blocklist for their full TTL. Record an issued-at
	// watermark so the gateway rejects any token with iat <= now.
	wmTTL := 24 * time.Hour
	if err := m.jtiBlocklist.SetRevokedBefore(ctx, tenantID.String(), userID.String(), time.Now().UTC(), wmTTL); err != nil {
		slog.Warn("SessionRevocationManager: failed to set revoked-before watermark",
			"tenant_id", tenantID, "user_id", userID, "error", err)
	}

	// 4. Revoke all refresh tokens in DB.
	refreshErr := m.refreshRepo.RevokeAllForUser(ctx, tenantID, userID)
	if refreshErr != nil {
		slog.Error("SessionRevocationManager: failed to revoke refresh tokens",
			"tenant_id", tenantID, "user_id", userID, "error", refreshErr)
	}
	// (#187 R74) the old code hardcoded 1 here regardless of outcome - the
	// incident-response caller read it as proof the refresh tokens died.
	if refreshErr == nil {
		result.RefreshRevoked = 1 // RevokeAllForUser doesn't return count; mark as attempted.
	}

	// (#187 R74) TOTAL failure must surface as an error: when BOTH DB
	// revocations failed, sessions and refresh tokens are all still alive
	// and the caller (password-change / posture-drop containment path)
	// must not mistake the result for success.
	if sessionsErr != nil && refreshErr != nil {
		// (#522 T1 R306) errors.Join keeps both store errors wrapped so
		// callers can errors.As/Is to classify retryable vs internal on the
		// total-failure path (the old %v flattening destroyed the types).
		return result, fmt.Errorf("session revocation failed: %w", stderrors.Join(sessionsErr, refreshErr))
	}

	// 5. Publish audit event.
	if m.auditPublisher != nil {
		event := audit.NewEvent("session.revoke", "success", tenantID, userID)
		event.Metadata = map[string]any{
			"reason":         reason,
			"sessions_count": result.SessionsRevoked,
			"jtis_count":     result.JTIsBlocked,
		}
		m.auditPublisher.PublishAsync(event)
	}

	slog.Info("SessionRevocationManager: user sessions revoked",
		"tenant_id", tenantID,
		"user_id", userID,
		"reason", reason,
		"sessions", result.SessionsRevoked,
		"jtis_blocked", result.JTIsBlocked,
	)

	return result, nil
}

// RevokeImpersonationJTI adds an impersonation token's JTI to the Redis blocklist
// so the gateway CAECheck middleware rejects it immediately.
// This closes the P0-2 gap: revoked impersonation tokens were still valid until expiry.
// (#197 R77) returns an error: the enforcement write must not be
// log-only - the caller reported success while the gateway kept accepting
// the impersonation JTI until expiry.
func (m *SessionRevocationManager) RevokeImpersonationJTI(ctx context.Context, jti string, expiresAt time.Time) error {
	if m.jtiBlocklist == nil || jti == "" {
		return nil
	}
	if expiresAt.IsZero() || expiresAt.Before(time.Now()) {
		expiresAt = time.Now().Add(15 * time.Minute) // fallback
	}
	if err := m.jtiBlocklist.Revoke(ctx, jti, expiresAt); err != nil {
		slog.Warn("SessionRevocationManager: failed to blocklist impersonation JTI",
			"jti", jti, "error", err)
		return fmt.Errorf("blocklist impersonation JTI: %w", err)
	}
	return nil
}
