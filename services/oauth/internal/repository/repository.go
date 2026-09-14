// Package repository defines data-access interfaces for the OAuth Service.
package repository

import (
	"context"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// ClientRepository manages OAuth client registrations.
type ClientRepository interface {
	CreateClient(ctx context.Context, client *domain.OAuthClient) error
	GetClientByID(ctx context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error)
	ListClients(ctx context.Context, tenantID uuid.UUID, pageSize, offset int) ([]*domain.OAuthClient, int, error)
	UpdateClient(ctx context.Context, tenantID uuid.UUID, clientID string, client *domain.OAuthClient) (*domain.OAuthClient, error)
	// UpdateClientSecret persists a rotated secret hash as a single targeted
	// column UPDATE (#228 R91): the old full-object UpdateClient never SET
	// client_secret_hash, so secret rotation silently no-opped on PG, and
	// its whole-row RMW reverted concurrent enable/scope changes.
	UpdateClientSecret(ctx context.Context, tenantID uuid.UUID, clientID, expectedOldHash, newSecretHash string) error
	DeleteClient(ctx context.Context, tenantID uuid.UUID, clientID string) error
}

// AuthorizationCodeRepository manages short-lived authorization codes.
type AuthorizationCodeRepository interface {
	CreateCode(ctx context.Context, code *domain.AuthorizationCode) error
	ConsumeCode(ctx context.Context, codeHash string) (*domain.AuthorizationCode, error)
	ResolveTenantFromCode(ctx context.Context, codeHash string) (uuid.UUID, error)
}

// IDTokenRepository stores ID token records for audit (the tokens themselves are stateless JWTs).
// It also manages refresh token records for rotation and reuse detection.
type IDTokenRepository interface {
	RecordIDToken(ctx context.Context, record *domain.IDTokenRecord) error
	StoreRefreshToken(ctx context.Context, record *domain.RefreshTokenRecord) error
	GetRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (*domain.RefreshTokenRecord, error)
	RevokeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) error
	// ConsumeRefreshToken atomically marks the token used+revoked if and only
	// if it is currently neither used nor revoked. consumed=false means the
	// token was already consumed (concurrent reuse) or does not exist. This
	// closes the check-then-use TOCTOU race in refresh-token rotation.
	ConsumeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (consumed bool, err error)
	RevokeAllRefreshTokens(ctx context.Context, tenantID, clientID uuid.UUID) error
	// RevokeRefreshTokensByUserClient revokes ONE user's refresh tokens for one
	// client - the middle tier of the reuse-detection escalation ladder
	// (family -> user+client -> client-wide). Narrower than RevokeAllRefreshTokens,
	// which logs out every user of the client.
	RevokeRefreshTokensByUserClient(ctx context.Context, tenantID, userID, clientID uuid.UUID) error
}
