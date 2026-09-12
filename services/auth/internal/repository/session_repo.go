package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	stderrors "errors"
	"log/slog"
	"time"

	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// (#29) sessions is RLS-FORCED (migration 036). All statements run through
// pkg/rls helpers carrying the tenant from ctx (ServeHTTP injects it from
// the gateway's X-Tenant-ID). No-tenant ctx degrades to plain execution
// (system ops / tests) - under enforced RLS that matches zero rows.

// SessionRepository manages session persistence.
type SessionRepository struct {
	db *pgxpool.Pool
}

func NewSessionRepository(db *pgxpool.Pool) *SessionRepository {
	return &SessionRepository{db: db}
}

// Create inserts a new session.
func (r *SessionRepository) Create(ctx context.Context, s *domain.Session) error {
	deviceInfo, _ := json.Marshal(s.DeviceInfo)
	metadata, _ := json.Marshal(s.Metadata)
	// (#29) INSERT needs app.tenant_id in the same tx (WITH CHECK).
	tx, err := rls.BeginTxWithTenant(ctx, r.db)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO sessions (id, tenant_id, user_id, token_hash, device_info, ip_address, user_agent, expires_at, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		s.ID, s.TenantID, s.UserID, s.TokenHash, deviceInfo, s.IPAddress, s.UserAgent, s.ExpiresAt, metadata,
	); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// FindByTokenHash looks up an active session by its token hash.
func (r *SessionRepository) FindByTokenHash(ctx context.Context, tokenHash string) (*domain.Session, error) {
	if _, err := tenant.FromContext(ctx); err != nil { // (#29) observability
		slog.Warn("session_repo: FindByTokenHash without tenant ctx - RLS may hide the row", "error", err)
	}
	row := rls.WithTenantQueryRow(ctx, r.db, `
		SELECT id, tenant_id, user_id, token_hash, device_info, COALESCE(ip_address::text, '') AS ip_address, user_agent,
		       expires_at, revoked_at, created_at, metadata
		FROM sessions
		WHERE token_hash = $1
		LIMIT 1`,
		tokenHash,
	)
	return scanSession(row)
}

// FindByID looks up a session by ID.
func (r *SessionRepository) FindByID(ctx context.Context, id uuid.UUID) (*domain.Session, error) {
	if _, err := tenant.FromContext(ctx); err != nil { // (#29) observability
		slog.Warn("session_repo: FindByID without tenant ctx - RLS may hide the row", "session_id", id, "error", err)
	}
	row := rls.WithTenantQueryRow(ctx, r.db, `
		SELECT id, tenant_id, user_id, token_hash, device_info, COALESCE(ip_address::text, '') AS ip_address, user_agent,
		       expires_at, revoked_at, created_at, metadata
		FROM sessions
		WHERE id = $1
		LIMIT 1`,
		id,
	)
	return scanSession(row)
}

// ListByUser returns all active sessions for a user within a tenant.
func (r *SessionRepository) ListByUser(ctx context.Context, tenantID, userID uuid.UUID) ([]*domain.Session, error) {
	rows, err := rls.WithTenantQuery(ctx, r.db, `
		SELECT id, tenant_id, user_id, token_hash, device_info, COALESCE(ip_address::text, '') AS ip_address, user_agent,
		       expires_at, revoked_at, created_at, metadata
		FROM sessions
		WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL
		  AND expires_at > now()
		ORDER BY created_at DESC
		LIMIT 200`,
		tenantID, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []*domain.Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, s)
	}
	return sessions, rows.Err()
}

// Revoke marks a session as revoked.
func (r *SessionRepository) Revoke(ctx context.Context, id uuid.UUID) error {
	tag, err := rls.WithTenantExec(ctx, r.db, `UPDATE sessions SET revoked_at = NOW() WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 { // (#33) already-revoked or RLS-hidden - observability for the security revoke
		slog.Warn("session_repo: Revoke matched 0 rows", "session_id", id)
	}
	return nil
}

// RevokeAllForUser revokes all active sessions for a user except the given one.
func (r *SessionRepository) RevokeAllForUser(ctx context.Context, tenantID, userID, exceptSessionID uuid.UUID) error {
	_, err := rls.WithTenantExec(ctx, r.db, `
		UPDATE sessions SET revoked_at = NOW()
		WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL AND id != $3`,
		tenantID, userID, exceptSessionID,
	)
	return err
}

// UpdateJTI writes the JTI and token expiry for a session (CAE Phase 2).
func (r *SessionRepository) UpdateJTI(ctx context.Context, sessionID uuid.UUID, jti string, tokenExp time.Time) error {
	_, err := rls.WithTenantExec(ctx, r.db, `
		UPDATE sessions SET jti = $2, token_exp = $3 WHERE id = $1`,
		sessionID, jti, tokenExp,
	)
	return err
}

// ListActiveJTIForUser returns JTI + token expiry for all active (non-revoked) sessions of a user.
func (r *SessionRepository) ListActiveJTIForUser(ctx context.Context, tenantID, userID uuid.UUID) ([]domain.SessionJTI, error) {
	rows, err := rls.WithTenantQuery(ctx, r.db, `
		SELECT id, jti, token_exp FROM sessions
		WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL AND jti IS NOT NULL`,
		tenantID, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []domain.SessionJTI
	for rows.Next() {
		var s domain.SessionJTI
		if err := rows.Scan(&s.SessionID, &s.JTI, &s.TokenExp); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// RevokeOldestForUser revokes the N oldest active sessions for a user (beyond a keep count).
// This enforces a per-user active session cap. Sessions are ordered by created_at ASC,
// so the oldest ones get revoked first.
func (r *SessionRepository) RevokeOldestForUser(ctx context.Context, tenantID, userID uuid.UUID, keepCount int) error {
	_, err := rls.WithTenantExec(ctx, r.db, `
		UPDATE sessions SET revoked_at = NOW()
		WHERE id IN (
			SELECT id FROM sessions
			WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL
			ORDER BY created_at ASC
			OFFSET $3
		)`,
		tenantID, userID, keepCount,
	)
	return err
}

// DeleteExpired removes sessions that have expired or been revoked.
// The cutoff grace period prevents deleting sessions that just expired
// (avoids race conditions with in-flight requests).
// (#29) Deliberately NOT tenant-scoped: system maintenance op spanning all
// tenants; runs from the cleanup job without request tenant ctx (an rls.*
// helper would degrade to plain execution anyway - kept explicit).
func (r *SessionRepository) DeleteExpired(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		DELETE FROM sessions
		WHERE (expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $1))`,
		cutoff,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func scanSession(row rowScanner) (*domain.Session, error) {
	var s domain.Session
	var deviceInfo, metadata []byte
	var revokedAt sql.NullTime

	err := row.Scan(
		&s.ID, &s.TenantID, &s.UserID, &s.TokenHash, &deviceInfo, &s.IPAddress, &s.UserAgent,
		&s.ExpiresAt, &revokedAt, &s.CreatedAt, &metadata,
	)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if deviceInfo != nil {
		if err := json.Unmarshal(deviceInfo, &s.DeviceInfo); err != nil {
			slog.Warn("session_repo: failed to unmarshal device_info", "session_id", s.ID, "error", err)
		}
	}
	if metadata != nil {
		if err := json.Unmarshal(metadata, &s.Metadata); err != nil {
			slog.Warn("session_repo: failed to unmarshal metadata", "session_id", s.ID, "error", err)
		}
	}
	if revokedAt.Valid {
		s.RevokedAt = &revokedAt.Time
	}
	return &s, nil
}
