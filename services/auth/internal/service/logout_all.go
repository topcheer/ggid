package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// LogoutAll revokes all sessions and refresh tokens for a user across all devices.
// (#957 R58) Access-token enforcement: the gateway honors only the Redis JTI
// blocklist + revoked-before watermark (it never queries the sessions table),
// so the DB revocations below alone left every outstanding access token valid
// until natural exp. The watermark mirrors SessionRevocationManager.RevokeUser
// step 3b (#120 R50) and also covers sessions whose jti never persisted
// (grant_password.go fail-open INSERT).
func (s *AuthService) LogoutAll(ctx context.Context, tenantID, userID uuid.UUID, exceptSessionID uuid.UUID) error {
	// 1. Revoke all sessions for the user (except the current one if specified).
	if err := s.sessionService.RevokeAllForUser(ctx, tenantID, userID, exceptSessionID); err != nil {
		return fmt.Errorf("revoke all sessions: %w", err)
	}

	// 2. Revoke all refresh tokens for the user.
	if err := s.tokenService.RevokeAllForUser(ctx, tenantID, userID); err != nil {
		return fmt.Errorf("revoke all refresh tokens: %w", err)
	}

	// 3. (#957 R58) Revoked-before watermark: any token with iat <= now is
	// rejected at the gateway even though its jti was never enumerated.
	if s.jtiBlocklist != nil {
		wmTTL := 24 * time.Hour
		if err := s.jtiBlocklist.SetRevokedBefore(ctx, tenantID.String(), userID.String(), time.Now().UTC(), wmTTL); err != nil {
			slog.Warn("logout-all: failed to set revoked-before watermark - outstanding access tokens survive until exp",
				"tenant_id", tenantID, "user_id", userID, "error", err)
		}
	}

	return nil
}
