// Package repository implements data-access for the Auth Service.
package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CredentialRepository manages credential persistence.
type CredentialRepository struct {
	db *pgxpool.Pool
}

func NewCredentialRepository(db *pgxpool.Pool) *CredentialRepository {
	return &CredentialRepository{db: db}
}

// FindByIDentifier looks up a credential by tenant + identifier (username or email).
func (r *CredentialRepository) FindByIDentifier(ctx context.Context, tenantID uuid.UUID, identifier string) (*domain.Credential, error) {
	// (#253 R102) rewritten as UNION arms so each lower() predicate can use
	// its expression index (062): an OR-join across two tables is evaluated
	// as a post-join filter and defeats every index - the unauthenticated
	// login / forgot-password path filter-scanned the tenant's credentials
	// per attempt. Arms are de-duplicated by UNION and each is an index
	// lookup on idx_credentials_tenant_lower_identifier /
	// idx_users_tenant_lower_email / idx_users_tenant_lower_username.
	// (#255 R103) deterministic precedence: exact identifier arm first,
	// then email, then username - the old form had no ORDER BY, so when a
	// username case-insensitively equals another user's email the pick
	// between the two accounts' credentials was arbitrary.
	row := r.db.QueryRow(ctx, `
		SELECT id, tenant_id, user_id, type, identifier, secret, metadata,
		       enabled, failed_attempts, locked_until, created_at, updated_at, last_used_at
		FROM (
			SELECT c.id, c.tenant_id, c.user_id, c.type, c.identifier, c.secret, c.metadata,
			       c.enabled, c.failed_attempts, c.locked_until, c.created_at, c.updated_at, c.last_used_at,
			       0 AS prec
			FROM credentials c
			WHERE c.tenant_id = $1 AND c.type = 'password'
			  AND lower(c.identifier) = lower($2)
			UNION
			SELECT c.id, c.tenant_id, c.user_id, c.type, c.identifier, c.secret, c.metadata,
			       c.enabled, c.failed_attempts, c.locked_until, c.created_at, c.updated_at, c.last_used_at,
			       1 AS prec
			FROM credentials c
			JOIN users u ON u.id = c.user_id AND u.tenant_id = c.tenant_id
			WHERE c.tenant_id = $1 AND c.type = 'password'
			  AND lower(u.email) = lower($2)
			UNION
			SELECT c.id, c.tenant_id, c.user_id, c.type, c.identifier, c.secret, c.metadata,
			       c.enabled, c.failed_attempts, c.locked_until, c.created_at, c.updated_at, c.last_used_at,
			       2 AS prec
			FROM credentials c
			JOIN users u ON u.id = c.user_id AND u.tenant_id = c.tenant_id
			WHERE c.tenant_id = $1 AND c.type = 'password'
			  AND lower(u.username) = lower($2)
		) m
		ORDER BY prec
		LIMIT 1`,
		tenantID, identifier,
	)
	return scanCredential(row)
}

// FindByUserID retrieves the password credential for a user.
func (r *CredentialRepository) FindByUserID(ctx context.Context, tenantID, userID uuid.UUID) (*domain.Credential, error) {
	row := r.db.QueryRow(ctx, `
		SELECT id, tenant_id, user_id, type, identifier, secret, metadata,
		       enabled, failed_attempts, locked_until, created_at, updated_at, last_used_at
		FROM credentials
		WHERE tenant_id = $1 AND user_id = $2 AND type = 'password'
		LIMIT 1`,
		tenantID, userID,
	)
	return scanCredential(row)
}

// Create inserts a new credential.
func (r *CredentialRepository) Create(ctx context.Context, c *domain.Credential) error {
	metadata, _ := json.Marshal(c.Metadata)
	_, err := r.db.Exec(ctx, `
		INSERT INTO credentials (tenant_id, user_id, type, identifier, secret, metadata, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		c.TenantID, c.UserID, c.Type, c.Identifier, c.Secret, metadata, c.Enabled,
	)
	if err != nil {
		return fmt.Errorf("create credential: %w", err)
	}
	// Also update users.password_hash — the LocalProvider reads from users table,
	// not credentials table. This keeps both in sync.
	if c.Type == "password" || c.Type == "" {
		// (#137 R56) tenant predicate added: identity owns the users
		// table and every sibling write carries it - this was the only
		// unscoped UPDATE.
		// (#381 R187 bonus P2, R188) the sync error used to be swallowed
		// (`_ = err`, "Non-fatal") which left a committed credential with
		// a STALE users.password_hash - and LocalProvider authenticates
		// against users.password_hash, so the user's OLD password remained
		// valid after a password change. Compensation-first: roll back the
		// credential we just inserted, then fail loudly - the caller
		// surfaces a retryable error instead of a silent half-state.
		if _, err := r.db.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1 AND tenant_id = $3`, c.UserID, c.Secret, c.TenantID); err != nil {
			slog.Error("credential create: users.password_hash sync failed - compensating",
				"user_id", c.UserID, "tenant_id", c.TenantID, "error", err)
			if _, delErr := r.db.Exec(ctx,
				`DELETE FROM credentials WHERE tenant_id = $1 AND user_id = $2 AND type = $3 AND identifier = $4`,
				c.TenantID, c.UserID, c.Type, c.Identifier); delErr != nil {
				slog.Error("credential create: compensation delete ALSO failed - manual reconciliation needed",
					"user_id", c.UserID, "tenant_id", c.TenantID, "delete_error", delErr, "sync_error", err)
			}
			return fmt.Errorf("sync users.password_hash: %w", err)
		}
	}
	return nil
}

// UpdateFailedAttempts atomically increments failed attempt count and sets lock state.
// Uses atomic SQL increment to prevent race condition where concurrent requests
// read the same count and overwrite each other, bypassing lockout.
// SECURITY (R231 P2-2): attempts==0 means successful login — reset the
// counter to 0 (not +1), preserving the atomic race-safe increment for
// failure increments. ea8be126e's unconditional +1 broke this: a success
// passing 0 incremented instead of clearing.
func (r *CredentialRepository) UpdateFailedAttempts(ctx context.Context, id uuid.UUID, attempts int, lockedUntil *time.Time) error {
	var q string
	if attempts == 0 {
		q = `UPDATE credentials SET failed_attempts = 0, locked_until = $2, updated_at = NOW() WHERE id = $1`
	} else {
		q = `UPDATE credentials SET failed_attempts = failed_attempts + 1, locked_until = $2, updated_at = NOW() WHERE id = $1`
	}
	_, err := r.db.Exec(ctx, q, id, lockedUntil)
	return err
}

// RecordFailedAttempt (#254 R103) increments the failure counter AND makes
// the lock decision in one statement. The old flow computed lockedUntil on a
// stale in-memory credential copy (RegisterFailedAttempt) and passed it to
// the atomic +1: N concurrent failures all read the same count, each decided
// "below threshold", each wrote locked_until=NULL - the DB count crossed the
// threshold with the lock never set (check-then-act race). Here the CASE
// evaluates against the row's own pre-increment count, so every racing
// caller reaches a consistent decision.
func (r *CredentialRepository) RecordFailedAttempt(ctx context.Context, id uuid.UUID, maxAttempts int, lockSeconds float64) error {
	_, err := r.db.Exec(ctx, `
		UPDATE credentials
		SET failed_attempts = failed_attempts + 1,
		    locked_until = CASE WHEN failed_attempts + 1 >= $2
		        THEN NOW() + make_interval(secs => $3::double precision)
		        ELSE locked_until END,
		    updated_at = NOW()
		WHERE id = $1`, id, maxAttempts, lockSeconds)
	return err
}

// UpdateSecret updates the password hash and resets failed attempts.
func (r *CredentialRepository) UpdateSecret(ctx context.Context, tenantID, id uuid.UUID, secret string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE credentials
		SET secret = $2, failed_attempts = 0, locked_until = NULL, updated_at = NOW(), last_used_at = NOW()
		WHERE id = $1`,
		id, secret,
	)
	if err != nil {
		return err
	}
	// Also sync users.password_hash for LocalProvider login
	if _, err := r.db.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = (SELECT user_id FROM credentials WHERE id = $1 AND tenant_id = $3) AND tenant_id = $3`, id, secret, tenantID); err != nil {
		return fmt.Errorf("sync password_hash to users table: %w", err)
	}
	return nil
}

// AddToHistory stores a password hash in the history table.
func (r *CredentialRepository) AddToHistory(ctx context.Context, tenantID, userID uuid.UUID, secret string) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO credential_history (tenant_id, user_id, secret)
		VALUES ($1, $2, $3)`,
		tenantID, userID, secret,
	)
	return err
}

// GetHistory retrieves the last N password hashes for reuse checking.
func (r *CredentialRepository) GetHistory(ctx context.Context, tenantID, userID uuid.UUID, limit int) ([]domain.CredentialHistoryEntry, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, tenant_id, user_id, secret, created_at
		FROM credential_history
		WHERE tenant_id = $1 AND user_id = $2
		ORDER BY created_at DESC
		LIMIT $3`,
		tenantID, userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []domain.CredentialHistoryEntry
	for rows.Next() {
		var e domain.CredentialHistoryEntry
		if err := rows.Scan(&e.ID, &e.TenantID, &e.UserID, &e.Secret, &e.CreatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// --- scanner ---

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCredential(row rowScanner) (*domain.Credential, error) {
	var c domain.Credential
	var metadata []byte
	var lockedUntil sql.NullTime
	var lastUsedAt sql.NullTime

	err := row.Scan(
		&c.ID, &c.TenantID, &c.UserID, &c.Type, &c.Identifier, &c.Secret, &metadata,
		&c.Enabled, &c.FailedAttempts, &lockedUntil, &c.CreatedAt, &c.UpdatedAt, &lastUsedAt,
	)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if metadata != nil {
		if err := json.Unmarshal(metadata, &c.Metadata); err != nil {
			slog.Warn("credential_repo: failed to unmarshal metadata", "credential_id", c.ID, "error", err)
		}
	}
	if lockedUntil.Valid {
		c.LockedUntil = &lockedUntil.Time
	}
	if lastUsedAt.Valid {
		c.LastUsedAt = &lastUsedAt.Time
	}
	return &c, nil
}
