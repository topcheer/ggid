package repository

import (
	"context"
	stderrors "errors"
	"database/sql"
	"log/slog"

	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgxpool"
)

// (#29) refresh_tokens is RLS-FORCED (migration 047). Every statement must
// carry the tenant context (injected by ServeHTTP from the gateway's
// X-Tenant-ID, itself derived from verified JWT claims). pkg/rls helpers
// degrade to plain pool execution when ctx has no tenant (system ops /
// tests), preserving prior behavior. Fail-closed note: under enforced RLS
// a tenant-less query matches zero rows - callers already treat that as
// not-found.

// RefreshTokenRepository manages refresh-token persistence.
type RefreshTokenRepository struct {
	db *pgxpool.Pool
}

func NewRefreshTokenRepository(db *pgxpool.Pool) *RefreshTokenRepository {
	return &RefreshTokenRepository{db: db}
}

// Create inserts a new refresh token.
func (r *RefreshTokenRepository) Create(ctx context.Context, t *domain.RefreshToken) error {
	var clientID any
	if t.ClientID != nil {
		clientID = *t.ClientID
	}
	var rotatedFrom any
	if t.RotatedFrom != nil {
		rotatedFrom = *t.RotatedFrom
	}
	// (#29) INSERT under RLS-FORCED 047 needs app.tenant_id set in the same
	// transaction (WITH CHECK derives from the policy) - login path carries
	// the tenant via ctx from X-Tenant-ID.
	tx, err := rls.BeginTxWithTenant(ctx, r.db)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO refresh_tokens (id, tenant_id, user_id, session_id, client_id, token_hash, scope, expires_at, rotated_from)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		t.ID, t.TenantID, t.UserID, t.SessionID, clientID, t.TokenHash, t.Scope, t.ExpiresAt, rotatedFrom,
	); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// FindByHash looks up a refresh token by its hash.
func (r *RefreshTokenRepository) FindByHash(ctx context.Context, tokenHash string) (*domain.RefreshToken, error) {
	// (#29) Tenant arrives via ctx (logout path is gateway-authenticated);
	// absence means an unfenced caller - observability per the #26 rule.
	if _, err := tenant.FromContext(ctx); err != nil {
		slog.Warn("refresh_token_repo: FindByHash without tenant ctx - RLS may hide the row", "error", err)
	}
	row := rls.WithTenantQueryRow(ctx, r.db, `
		SELECT id, tenant_id, user_id, session_id, client_id, token_hash, scope,
		       expires_at, rotated_from, revoked_at, created_at
		FROM refresh_tokens
		WHERE token_hash = $1
		LIMIT 1`,
		tokenHash,
	)
	return scanRefreshToken(row)
}

// Revoke marks a token as revoked.
func (r *RefreshTokenRepository) Revoke(ctx context.Context, id uuid.UUID) error {
	tag, err := rls.WithTenantExec(ctx, r.db, `UPDATE refresh_tokens SET revoked_at = NOW() WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 { // (#33) concurrent revoke is benign; RLS-hiding is not - observability either way
		slog.Warn("refresh_token_repo: Revoke matched 0 rows", "token_id", id)
	}
	return nil
}

// ConsumeRefreshToken atomically finds and revokes a refresh token in a single
// UPDATE, preventing TOCTOU race where concurrent requests both read the same
// token before either revokes it. Returns the token if exactly one row was
// affected (i.e., the caller won the race).
func (r *RefreshTokenRepository) ConsumeRefreshToken(ctx context.Context, tokenHash string) (*domain.RefreshToken, error) {
	row := rls.WithTenantQueryRow(ctx, r.db, `
		UPDATE refresh_tokens
		SET revoked_at = NOW()
		WHERE token_hash = $1
		  AND revoked_at IS NULL
		RETURNING id, tenant_id, user_id, session_id, client_id, token_hash, scope,
		          expires_at, rotated_from, revoked_at, created_at`,
		tokenHash,
	)
	rt, err := scanRefreshToken(row)
	if err != nil {
		return nil, err // pgx.ErrNoRows if already consumed or not found
	}
	return rt, nil
}

// RevokeAllForSession revokes all refresh tokens tied to a session.
func (r *RefreshTokenRepository) RevokeAllForSession(ctx context.Context, sessionID uuid.UUID) error {
	tag, err := rls.WithTenantExec(ctx, r.db, `UPDATE refresh_tokens SET revoked_at = NOW() WHERE session_id = $1`, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 { // (#33)
		slog.Warn("refresh_token_repo: RevokeAllForSession matched 0 rows", "session_id", sessionID)
	}
	return nil
}

// RevokeAllForUser revokes all active refresh tokens for a user.
func (r *RefreshTokenRepository) RevokeAllForUser(ctx context.Context, tenantID, userID uuid.UUID) error {
	tag, err := rls.WithTenantExec(ctx, r.db, `
		UPDATE refresh_tokens SET revoked_at = NOW()
		WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL`,
		tenantID, userID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 { // (#33→R14) 0 rows is NORMAL here (idempotent logout-all, lockout of idle account) - Debug, not Warn
		slog.Debug("refresh_token_repo: RevokeAllForUser matched 0 rows", "tenant_id", tenantID, "user_id", userID)
	}
	return nil
}

func scanRefreshToken(row rowScanner) (*domain.RefreshToken, error) {
	var t domain.RefreshToken
	var clientID, rotatedFrom sql.NullString
	var revokedAt sql.NullTime

	err := row.Scan(
		&t.ID, &t.TenantID, &t.UserID, &t.SessionID, &clientID, &t.TokenHash, &t.Scope,
		&t.ExpiresAt, &rotatedFrom, &revokedAt, &t.CreatedAt,
	)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if clientID.Valid {
		if id, err := uuid.Parse(clientID.String); err == nil {
			t.ClientID = &id
		}
	}
	if rotatedFrom.Valid {
		if id, err := uuid.Parse(rotatedFrom.String); err == nil {
			t.RotatedFrom = &id
		}
	}
	if revokedAt.Valid {
		t.RevokedAt = &revokedAt.Time
	}
	return &t, nil
}
