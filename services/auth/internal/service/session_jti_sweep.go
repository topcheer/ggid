package service

import (
	"context"
	"log/slog"
)

// blocklistSessionJTIs sweeps the per-session jti registry so every access
// token the session ever minted (not just the one presented on logout) is
// blocklisted. Called on logout / logout-by-jti / revoke paths.
//
// Pentest 2026-12-01 (S2-2): sessions.jti holds only the LATEST token; a
// refresh rotates it, so the rotated-away token stayed valid until exp.
// No-op when the blocklist is nil (dev mode) or the session has no registry
// (token minted before this change) - the caller already revoked the session
// row and the presented jti, which is the pre-existing behaviour.
func (s *AuthService) blocklistSessionJTIs(ctx context.Context, sessionID string) {
	if s.jtiBlocklist == nil || sessionID == "" {
		return
	}
	n, err := s.jtiBlocklist.RevokeSessionJTIs(ctx, sessionID)
	if err != nil {
		slog.Warn("logout: session jti registry sweep failed - rotated access tokens of this session survive until exp",
			"session_id", sessionID, "error", err)
		return
	}
	if n > 1 {
		slog.Info("logout: blocklisted rotated access tokens of session", "session_id", sessionID, "count", n)
	}
}
