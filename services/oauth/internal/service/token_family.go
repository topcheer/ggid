package service

import (
	"context"
	"log/slog"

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

// SetTokenFamilyStore injects the family registry (PG-backed in production).
func (s *OAuthService) SetTokenFamilyStore(store TokenFamilyStore) {
	s.tokenFamilyStore = store
}
