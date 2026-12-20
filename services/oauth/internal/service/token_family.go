package service

import (
	"context"
	"log/slog"
	"time"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// token_family.go — Task-E: RFC 6749 §10.4 refresh-token rotation families.
//
// A family groups all refresh tokens descending from one initial grant.
// On each rotation the family registry is updated; when a rotated/revoked
// token is presented (reuse = theft signal), the whole family is revoked.

// TokenFamilyStore persists token-family metadata. Implementations must be
// safe for concurrent use. The store is nil-safe: when nil, family tracking
// is skipped and reuse detection falls back to client-wide revocation.
type TokenFamilyStore interface {
	// RegisterRotation records that oldTokenID rotated into newTokenID.
	RegisterRotation(ctx context.Context, familyID, oldTokenID, newTokenID string) error
	// MarkTheft flags the family as compromised (reuse detected).
	MarkTheft(ctx context.Context, familyID string) error
	// GetFamily returns the family record (for the token-families API view).
	GetFamily(ctx context.Context, familyID string) (map[string]any, error)
}

// FamilyRevoker is an optional capability of the token repository for
// family-scoped revocation (PG repo implements it; memory/mocks may not).
type FamilyRevoker interface {
	RevokeRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) error
}

// RefreshReplayClaimer is an optional capability of the token repository:
// the refresh replay grace's atomic yes (grant_refresh_replay.go). It
// accepts exactly one replay of a token that a rotation consumed at most
// grace ago and reports when that rotation consumed the token. claimed is
// false for a token outside the window, one already replayed, one no
// rotation ever consumed, and one whose family holds no live token any more -
// the successor of the lost rotation was revoked or swept since, so whatever
// is presented is not a client that lost an answer. The PG and the in-memory
// repository implement it.
type RefreshReplayClaimer interface {
	ClaimRefreshReplay(ctx context.Context, tenantID uuid.UUID, tokenHash, familyID string, grace time.Duration) (claimed bool, usedAt time.Time, err error)
}

// FamilyLiveness is an optional capability of the token repository: how many
// live refresh tokens a family holds. The refresh replay grace checks after
// it issued its pair that the family holds that one and no other (a chain
// has a single live token; a second one means a rotation of the successor
// slipped in beside the replay).
type FamilyLiveness interface {
	CountLiveRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) (int, error)
}

// revokeFamily revokes all tokens in a family when the repo supports it,
// otherwise revokes all tokens for the client (legacy behavior).
func (s *OAuthService) revokeFamily(ctx context.Context, tenantID, userID, clientID uuid.UUID, familyID string) {
	// (R18) Escalation ladder, narrowest first: family -> user+client ->
	// client-wide. Previously ANY family-revoke failure jumped straight to
	// client-wide (every user of the client forced to re-login); the
	// user+client middle tier contains the blast radius to the affected
	// user's own sessions for that client while still revoking the stolen
	// family (families are per user+client by construction).
	if familyID != "" {
		if fr, ok := s.tokenRepo.(FamilyRevoker); ok {
			if err := fr.RevokeRefreshTokensByFamily(ctx, tenantID, familyID); err == nil {
				return
			} else {
				slog.Warn("RevokeRefreshTokensByFamily failed, escalating to user+client",
					"family_id", familyID, "error", err)
			}
		}
	}
	if err := s.tokenRepo.RevokeRefreshTokensByUserClient(ctx, tenantID, userID, clientID); err == nil {
		return
	} else {
		slog.Warn("RevokeRefreshTokensByUserClient failed, escalating to client-wide (all users of this client will be logged out)",
			"tenant_id", tenantID, "user_id", userID, "client_id", clientID, "error", err)
	}
	if err := s.tokenRepo.RevokeAllRefreshTokens(ctx, tenantID, clientID); err != nil {
		slog.Error("RevokeAllRefreshTokens failed — stolen tokens may remain valid",
			"tenant_id", tenantID, "client_id", clientID, "error", err)
	}
}

// killSessionOnTheft is the access-token half of the RFC 6749 §10.4 theft
// response (pentest 2026-12-01 S2-6b). revokeFamily only kills refresh
// tokens: the access tokens already minted for the session - including the
// one stored next to the stolen refresh token - stayed valid until exp even
// though the theft had been detected. Mirror the logout path (#704 R71):
// blocklist every jti the session minted through the per-session registry,
// then mark the session row revoked so the DB tier (IsTokenRevoked, the
// refresh grant's 4c check, the session-management face) converges too.
// Both steps are best-effort and must never mask the theft response itself.
func (s *OAuthService) killSessionOnTheft(ctx context.Context, tenantID, sessionID uuid.UUID, reason string) {
	if sessionID == uuid.Nil {
		return
	}
	sid := sessionID.String()
	if n, err := ggidauth.RevokeSessionJTIs(ctx, s.jtiStore, sid); err != nil {
		slog.Warn("oauth: theft response - session jti sweep failed, minted access tokens survive until exp",
			"session_id", sid, "reason", reason, "error", err)
	} else if n > 0 {
		slog.Warn("oauth: theft response - blocklisted session access tokens",
			"session_id", sid, "jtis", n, "reason", reason)
	}

	// sessions is RLS-FORCED (036): a tenant-less UPDATE silently no-ops.
	// Detach from the request context so a client disconnect between the
	// theft detection and the DB write cannot cancel the revocation.
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stmt := `UPDATE sessions SET revoked_at = NOW() WHERE id = $1 AND revoked_at IS NULL`
	if p := s.rlsPool(); p != nil {
		tctx := tenant.WithContext(dbCtx, &tenant.Context{TenantID: tenantID})
		if _, err := rls.WithTenantExec(tctx, p, stmt, sid); err != nil {
			slog.Warn("oauth: theft response - session revoke (tenant-scoped) failed",
				"session_id", sid, "reason", reason, "error", err)
		}
		return
	}
	if s.pool != nil {
		// Test seam (line-699 pattern): fakes fall back to raw exec.
		if _, err := s.pool.Exec(dbCtx, stmt, sid); err != nil {
			slog.Warn("oauth: theft response - session revoke failed",
				"session_id", sid, "reason", reason, "error", err)
		}
	}
}

// SetTokenFamilyStore injects the family registry (PG-backed in production).
func (s *OAuthService) SetTokenFamilyStore(store TokenFamilyStore) {
	s.tokenFamilyStore = store
}
