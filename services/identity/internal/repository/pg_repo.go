// Package repository implements data access for the Identity Service using pgx/v5.
package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/authprovider"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgRepo implements UserRepository using a pgxpool connection.
type pgRepo struct {
	pool *pgxpool.Pool
}

// NewPGRepository creates a new UserRepository backed by the given pool.
func NewPGRepository(pool *pgxpool.Pool) UserRepository {
	return &pgRepo{pool: pool}
}

// Pool returns the underlying connection pool.
func (r *pgRepo) Pool() *pgxpool.Pool { return r.pool }

// --- Helpers ---

// setTenantRLS sets the app.tenant_id session variable so that PostgreSQL
// Row Level Security policies filter rows automatically.
func setTenantRLS(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String())
	if err != nil {
		return fmt.Errorf("set tenant RLS: %w", err)
	}
	return nil
}

// isDuplicateKey returns true if err is a PostgreSQL unique violation.
func isDuplicateKey(err error) bool {
	var pgErr *pgconn.PgError
	return stderrors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isNoRows returns true if err is pgx.ErrNoRows.
func isNoRows(err error) bool {
	return stderrors.Is(err, pgx.ErrNoRows)
}

// hashToken returns a hex-encoded SHA-256 hash of the plaintext token.
func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// --- User CRUD ---

const createUserSQL = `
INSERT INTO users (id, tenant_id, username, email, phone, status, email_verified, phone_verified,
    primary_email_id, display_name, avatar_url, locale, timezone, password_hash,
    is_anonymous, anonymous_device_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING created_at, updated_at`

func (r *pgRepo) CreateUser(ctx context.Context, user *domain.User) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, user.TenantID); err != nil {
		return err
	}

	var primaryEmailID any
	if user.PrimaryEmailID != nil {
		primaryEmailID = user.PrimaryEmailID
	}
	var anonymousDeviceID any
	if user.AnonymousDeviceID != "" {
		anonymousDeviceID = user.AnonymousDeviceID
	}

	err = tx.QueryRow(ctx, createUserSQL,
		user.ID, user.TenantID, user.Username, user.Email, user.Phone,
		string(user.Status), user.EmailVerified, user.PhoneVerified,
		primaryEmailID, user.DisplayName, user.AvatarURL, user.Locale,
		user.Timezone, user.PasswordHash,
		user.IsAnonymous, anonymousDeviceID,
	).Scan(&user.CreatedAt, &user.UpdatedAt)

	if err != nil {
		if isDuplicateKey(err) {
			return ggiderrors.AlreadyExists("user", user.Username)
		}
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "create user", err)
	}

	return tx.Commit(ctx)
}

const userColumns = `
    id, tenant_id, username, email, phone, status, email_verified, phone_verified,
    primary_email_id, display_name, avatar_url, locale, timezone,
    last_login_at, last_login_ip, password_hash, created_at, updated_at, deleted_at,
    is_anonymous, anonymous_device_id`

func scanUser(row pgx.Row) (*domain.User, error) {
	u := &domain.User{}
	var (
		status          string
		primaryEmail    *uuid.UUID
		lastLoginAt     *time.Time
		lastLoginIP     *string
		deletedAt       *time.Time
		anonymousDevice *string
	)

	err := row.Scan(
		&u.ID, &u.TenantID, &u.Username, &u.Email, &u.Phone, &status,
		&u.EmailVerified, &u.PhoneVerified, &primaryEmail, &u.DisplayName,
		&u.AvatarURL, &u.Locale, &u.Timezone, &lastLoginAt, &lastLoginIP,
		&u.PasswordHash, &u.CreatedAt, &u.UpdatedAt, &deletedAt,
		&u.IsAnonymous, &anonymousDevice,
	)
	if err != nil {
		return nil, err
	}

	u.Status = domain.UserStatus(status)
	u.PrimaryEmailID = primaryEmail
	u.LastLoginAt = lastLoginAt
	u.DeletedAt = deletedAt
	if anonymousDevice != nil {
		u.AnonymousDeviceID = *anonymousDevice
	}
	if lastLoginIP != nil {
		if addr, err := netip.ParseAddr(*lastLoginIP); err == nil {
			u.LastLoginIP = &addr
		}
	}
	return u, nil
}

func (r *pgRepo) GetUserByID(ctx context.Context, tenantID, id uuid.UUID) (*domain.User, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	row := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`, userColumns), id, tenantID)
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", id.String())
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get user", err)
	}

	tx.Commit(ctx) // read-only tx: commit result irrelevant (#359 note)
	return user, nil
}

func (r *pgRepo) GetUserByUsername(ctx context.Context, tenantID uuid.UUID, username string) (*domain.User, error) {
	return r.getUserByColumn(ctx, tenantID, "username = $1", username)
}

func (r *pgRepo) GetUserByEmail(ctx context.Context, tenantID uuid.UUID, email string) (*domain.User, error) {
	// An anonymous device user has no address: users.email is ''. A lookup by
	// the empty address is nobody's address, so it must not find one of them.
	if strings.TrimSpace(email) == "" {
		return nil, ggiderrors.NotFound("user", "")
	}
	// (#250 R100) case-insensitive match: legacy rows may hold mixed case
	// and callers may pass either variant - lower() on both sides.
	return r.getUserByColumn(ctx, tenantID, "lower(email) = lower($1)", email)
}

func (r *pgRepo) getUserByColumn(ctx context.Context, tenantID uuid.UUID, where, value string) (*domain.User, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`SELECT %s FROM users WHERE %s AND tenant_id = $2 AND deleted_at IS NULL`, userColumns, where)
	row := tx.QueryRow(ctx, query, value, tenantID)
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", value)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get user", err)
	}

	tx.Commit(ctx) // read-only tx: commit result irrelevant (#359 note)
	return user, nil
}

// (#284 R115) username/email previously absent from this UPDATE: the
// #279 SCIM write-back mapping was dead code - a PUT changing userName
// returned 200 with an etag computed from the unchanged row (RFC 7644
// silent data loss + IdP sync retry amplification). Both columns now
// persist; UNIQUE(tenant_id,username) violations map to a conflict error.
const updateUserSQL = `
UPDATE users SET
    username = COALESCE($3, username),
    email = COALESCE($4, email),
    phone = COALESCE($5, phone),
    display_name = COALESCE($6, display_name),
    avatar_url = COALESCE($7, avatar_url),
    locale = COALESCE($8, locale),
    timezone = COALESCE($9, timezone),
    updated_at = NOW()
WHERE id = $2 AND tenant_id = $1 AND deleted_at IS NULL
RETURNING %s`

func (r *pgRepo) UpdateUser(ctx context.Context, tenantID, id uuid.UUID, input *domain.UpdateUserInput) (*domain.User, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(updateUserSQL, userColumns)
	row := tx.QueryRow(ctx, query, tenantID, id, input.Username, input.Email,
		input.Phone, input.DisplayName, input.AvatarURL, input.Locale, input.Timezone)
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", id.String())
		}
		if isDuplicateKey(err) {
			return nil, ggiderrors.New(ggiderrors.ErrAlreadyExists,
				"username or email already taken in this tenant")
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "update user", err)
	}

	if err := tx.Commit(ctx); err != nil {
		// (#359 R169) bare commit: a failed COMMIT (conn drop at the
		// boundary, deadlock abort, ctx-cancel) rolled the tx back via the
		// deferred Rollback but still returned 200 - with a false audit
		// 'user.status_change success' and an SCIM etag from a row that
		// was never persisted. Precedent: CreateUser :105 returns the
		// commit error; mfa_pg_repo.go:220 checks it.
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit update user", err)
	}
	return user, nil
}

const deleteUserSQL = `
UPDATE users SET status = $3, deleted_at = NOW(), updated_at = NOW()
WHERE id = $2 AND tenant_id = $1 AND deleted_at IS NULL`

func (r *pgRepo) DeleteUser(ctx context.Context, tenantID, id uuid.UUID) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, deleteUserSQL, tenantID, id, string(domain.UserStatusDeleted))
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "delete user", err)
	}
	if tag.RowsAffected() == 0 {
		return ggiderrors.NotFound("user", id.String())
	}

	// Cascade cleanup: remove orphaned credentials and role assignments.
	// These tables lack ON DELETE CASCADE FK constraints, so we clean them
	// explicitly within the same transaction to prevent security-relevant
	// orphan data (password hashes, permission bindings) from persisting.
	// (#HIGH-1) The predicate shape comes from OwnedTable: four members have
	// no tenant_id column and the old blanket `AND tenant_id = $2` aborted
	// the tx with 42703. The table name and driver error stay in the server
	// log; the client gets a generic message (no schema leak).
	for _, t := range UserOwnedTables {
		if _, err := tx.Exec(ctx, t.DeleteByUserSQL(), t.UserArgs(id, tenantID)...); err != nil {
			slog.Error("DeleteUser: cascade cleanup failed", "table", t.Name, "user_id", id, "tenant_id", tenantID, "error", err)
			return ggiderrors.Wrap(ggiderrors.ErrInternal, "cleanup failed", err)
		}
	}

	return tx.Commit(ctx)
}

func (r *pgRepo) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, filter.TenantID); err != nil {
		return nil, err
	}

	var (
		where  = []string{"deleted_at IS NULL"}
		args   = []any{}
		argIdx = 1
	)

	// Explicit tenant_id filter as defense-in-depth.
	// RLS is configured but the ggid DB role has BYPASSRLS, so RLS policies
	// are silently skipped. This WHERE clause ensures tenant isolation regardless.
	if filter.TenantID != uuid.Nil {
		where = append(where, fmt.Sprintf("tenant_id = $%d", argIdx))
		args = append(args, filter.TenantID)
		argIdx++
	}

	if filter.Search != "" {
		// (#503 R291) smart-search scores username/email/display_name/phone,
		// so the pushed-down disjunction must cover all four - the old
		// two-column predicate let the server fall back to full-corpus
		// pulls (see smart_search_handler listUsersCapped history).
		where = append(where, userSearchPredicate(argIdx))
		args = append(args, "%"+escapeLikeWildcards(filter.Search)+"%")
		argIdx++
	}
	// (#133) exact-match point predicates for machine callers
	// (HTTPIdentityClient.GetUser): unique-index equality instead of the
	// ILIKE pattern + linear fallback that missed users beyond page 1.
	if filter.UsernameExact != "" {
		where = append(where, fmt.Sprintf("username = $%d", argIdx))
		args = append(args, filter.UsernameExact)
		argIdx++
	}
	if filter.EmailExact != "" {
		where = append(where, fmt.Sprintf("email = $%d", argIdx))
		args = append(args, filter.EmailExact)
		argIdx++
	}
	if filter.Status != nil {
		where = append(where, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, string(*filter.Status))
		argIdx++
	}

	// (#827 R40) keyset cursor: strictly after (created_at, id) in the
	// stable total order (#373 R179 id tiebreak). Honored only for the
	// default created_at-ASC shape (the export loop's sort); other sorts
	// keep OFFSET paging. idx_users_created_at backs the seek.
	if filter.CursorCreatedAt != nil && (filter.SortBy == "" || filter.SortBy == "created_at") && !filter.SortDesc {
		where = append(where, fmt.Sprintf("(created_at, id) > ($%d::timestamptz, $%d::uuid)", argIdx, argIdx+1))
		args = append(args, *filter.CursorCreatedAt, filter.CursorID)
		argIdx += 2
	}

	whereClause := strings.Join(where, " AND ")

	// Count total. Skipped in keyset mode (#827 R40): the export loop
	// pages to exhaustion and never reads Total, and the per-page count(*)
	// is a full scan - at 1k pages that is half the N^2 cost being fixed.
	total := 0
	if filter.CursorCreatedAt == nil {
		countQuery := fmt.Sprintf("SELECT count(*) FROM users WHERE %s", whereClause)
		if err := tx.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "count users", err)
		}
	}

	// Build ORDER BY.
	sortBy := "created_at"
	switch filter.SortBy {
	case "username", "email", "updated_at":
		sortBy = filter.SortBy
	}
	orderDir := "ASC"
	if filter.SortDesc {
		orderDir = "DESC"
	}

	pageSize := filter.PageSize
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	// (#373 R179) unique secondary key: the default created_at (and
	// updated_at) are NOT unique - tied rows may reorder between page
	// boundaries under OFFSET paging, silently duplicating or dropping
	// rows. id keeps the total order stable.
	query := fmt.Sprintf(
		"SELECT %s FROM users WHERE %s ORDER BY %s %s, id %s LIMIT $%d OFFSET $%d",
		userColumns, whereClause, sortBy, orderDir, orderDir, argIdx, argIdx+1,
	)
	args = append(args, pageSize, filter.Offset)

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "list users", err)
	}
	defer rows.Close()

	var users []*domain.User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "scan user", err)
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "iterate users", err)
	}

	result := &domain.ListUsersResult{
		Users: users,
		Total: total,
	}
	if filter.CursorCreatedAt != nil {
		// (#827 R40) keyset mode: NextOffset is only a has-more signal
		// (the exact offset is unknowable without the skipped count). A
		// full page claims "more"; the final short page - or one extra
		// empty fetch when the total divides evenly - signals stop via 0.
		if len(users) == pageSize {
			result.NextOffset = pageSize
		}
	} else if filter.Offset+pageSize < total {
		result.NextOffset = filter.Offset + pageSize
	}

	tx.Commit(ctx)
	return result, nil
}

const setUserStatusSQL = `
UPDATE users SET status = $3, updated_at = NOW()
WHERE id = $2 AND tenant_id = $1 AND deleted_at IS NULL
RETURNING %s`

// GetUserByIDAnyStatus is the restore-path fetch: unlike GetUserByID it
// does NOT filter deleted rows (#283 R115) - RestoreUser must be able to
// see (and gate on) soft-deleted users; the previous fetch 404'd on them,
// making the whole restore flow dead in production.
func (r *pgRepo) GetUserByIDAnyStatus(ctx context.Context, tenantID, id uuid.UUID) (*domain.User, error) {
	// sa-183: RLS is ENABLEd + FORCEd on users (mig 036/061) and pool-level
	// reads never set app.tenant_id - a raw pool.QueryRow returns 0 rows
	// under non-superuser roles, making restore dead in production again.
	// Mirror the sibling read pattern (tx + setTenantRLS).
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)
	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}
	row := tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT %s FROM users WHERE id = $1 AND tenant_id = $2`, userColumns),
		id, tenantID)
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", id.String())
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get user", err)
	}
	tx.Commit(ctx)
	return user, nil
}

// RestoreDeletedUser is the ONLY owner of the deleted->active flip
// (#283 R115): conditional UPDATE so a concurrent double-restore or a
// racing activate cannot both win; zero rows = not in the deleted state.
func (r *pgRepo) RestoreDeletedUser(ctx context.Context, tenantID, id uuid.UUID) (*domain.User, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	row := tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE users SET status = 'active', updated_at = NOW(), deleted_at = NULL
WHERE id = $2 AND tenant_id = $1 AND status = 'deleted'
RETURNING %s`, userColumns), tenantID, id)
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.New(ggiderrors.ErrFailedPrecondition, "user is not in the deleted state")
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "restore user", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit restore", err)
	}
	return user, nil
}

func (r *pgRepo) SetUserStatus(ctx context.Context, tenantID, id uuid.UUID, status domain.UserStatus) (*domain.User, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	// When restoring to active, also clear deleted_at so the user is fully
	// un-deleted. Without this, status=active + deleted_at!=NULL causes
	// cleanup scripts to delete their credentials again.
	//
	// (#283 R115) the active branch previously had NO predicate and no
	// RowsAffected guard: any setStatus(active) call (admin unlock /
	// activate / PUT status:active) silently UN-DELETED a cascade-deleted
	// user - bypassing the #276 half-orphan gate and the #261 re-claim,
	// and a delete->activate loop repeatedly drained user_count. The
	// deleted->active flip is now exclusively owned by RestoreUser below;
	// this path refuses deleted users.
	query := fmt.Sprintf(setUserStatusSQL, userColumns)
	if status == domain.UserStatusActive {
		query = fmt.Sprintf(`
UPDATE users SET status = $3, updated_at = NOW(), deleted_at = NULL
WHERE id = $2 AND tenant_id = $1 AND status <> 'deleted'
RETURNING %s`, userColumns)
	}
	row := tx.QueryRow(ctx, query, tenantID, id, string(status))
	user, err := scanUser(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", id.String())
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "set user status", err)
	}

	// SECURITY: When locking/disabling a user, immediately revoke all sessions
	// and tokens to prevent continued access with existing credentials.
	// All cascade operations include tenant_id filter and check errors.
	if status == domain.UserStatusLocked || status == domain.UserStatusDisabled {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND tenant_id = $2`, id, tenantID); err != nil {
			tx.Rollback(ctx)
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "cascade delete sessions", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked = true, revoked_at = NOW() WHERE user_id = $1 AND tenant_id = $2 AND revoked = false`, id, tenantID); err != nil {
			tx.Rollback(ctx)
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "cascade revoke refresh tokens", err)
		}
		// (#784 R31) The old `DELETE FROM api_keys WHERE user_id = ...` hit a
		// column that does not exist (047_api_keys.sql has no user_id; api_keys
		// are tenant-level service keys) - 42703 aborted this whole tx, so
		// every lock/disable operation 500'd. Tenant-level keys survive user
		// lock by design; revoke them through their own admin surface.
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit set user status", err)
	}
	return user, nil
}

const updateLastLoginSQL = `
UPDATE users SET last_login_at = NOW(), last_login_ip = $3, updated_at = NOW()
WHERE id = $2 AND tenant_id = $1`

func (r *pgRepo) UpdateLastLogin(ctx context.Context, tenantID, id uuid.UUID, ip string) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	_, err = tx.Exec(ctx, updateLastLoginSQL, tenantID, id, ip)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "update last login", err)
	}

	return tx.Commit(ctx)
}

const updatePasswordSQL = `
UPDATE users SET password_hash = $3, updated_at = NOW()
WHERE id = $2 AND tenant_id = $1 AND deleted_at IS NULL`

func (r *pgRepo) UpdatePassword(ctx context.Context, tenantID, id uuid.UUID, passwordHash string) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, updatePasswordSQL, tenantID, id, passwordHash)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "update password", err)
	}
	if tag.RowsAffected() == 0 {
		return ggiderrors.NotFound("user", id.String())
	}

	// Sync credentials.secret so the auth service LocalProvider can verify
	// the new password. Without this, users.password_hash and
	// credentials.secret diverge, breaking login after a password change
	// performed through the identity service.
	tag, err = tx.Exec(ctx, `
		UPDATE credentials SET secret = $3, failed_attempts = 0, locked_until = NULL, updated_at = NOW()
		WHERE identifier = (SELECT username FROM users WHERE id = $2 AND tenant_id = $1)
		  AND type = 'password' AND tenant_id = $1`,
		tenantID, id, passwordHash)
	if err != nil {
		// (#122 R51) SECURITY: a sync failure was previously swallowed
		// (slog.Warn + commit + success). But production login verifies
		// against credentials.secret (auth local_provider), so an admin
		// rotating a compromised account's password got a 200 while the
		// OLD stolen password kept working. Fail honestly: no commit, the
		// deferred rollback undoes the users update, password unchanged.
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "sync credentials.secret", err)
	}
	if tag.RowsAffected() == 0 {
		// (#122 R51) a missing credentials row was also silently skipped
		// (pgx Exec returns no error on 0 rows). Insert one in the same tx
		// (mirrors registration_handler) so the dual-table invariant holds
		// and the user can actually log in locally.
		if _, err := tx.Exec(ctx, `
			INSERT INTO credentials (tenant_id, user_id, type, identifier, secret, enabled)
			VALUES ($1, $2, 'password', (SELECT username FROM users WHERE id = $2 AND tenant_id = $1), $3, true)
			ON CONFLICT DO NOTHING`,
			tenantID, id, passwordHash); err != nil {
			return ggiderrors.Wrap(ggiderrors.ErrInternal, "insert credentials row", err)
		}
	}

	return tx.Commit(ctx)
}

// --- Credential lookup ---

const getCredentialSQL = `
SELECT id, username, email, status, password_hash
FROM users
WHERE tenant_id = $1
  AND (username = $2 OR email = $2)
  AND deleted_at IS NULL`

func (r *pgRepo) GetCredentialByUsername(ctx context.Context, tenantID uuid.UUID, username string) (*authprovider.LocalCredential, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	var cred authprovider.LocalCredential
	var status string
	err = tx.QueryRow(ctx, getCredentialSQL, tenantID, username).
		Scan(&cred.UserID, &cred.Username, &cred.Email, &status, &cred.PasswordHash)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("user", username)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get credential", err)
	}
	cred.Status = status

	tx.Commit(ctx)
	return &cred, nil
}

// --- Email management ---

const userEmailColumns = `id, user_id, email, is_primary, verified_at, created_at`

func scanUserEmail(row pgx.Row) (*domain.UserEmail, error) {
	e := &domain.UserEmail{}
	err := row.Scan(&e.ID, &e.UserID, &e.Email, &e.IsPrimary, &e.VerifiedAt, &e.CreatedAt)
	if err != nil {
		return nil, err
	}
	return e, nil
}

func (r *pgRepo) ListUserEmails(ctx context.Context, tenantID, userID uuid.UUID) ([]*domain.UserEmail, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`SELECT %s FROM user_emails WHERE user_id = $1 ORDER BY is_primary DESC, created_at ASC`, userEmailColumns)
	rows, err := tx.Query(ctx, query, userID)
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "list emails", err)
	}
	defer rows.Close()

	var emails []*domain.UserEmail
	for rows.Next() {
		e, err := scanUserEmail(rows)
		if err != nil {
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "scan email", err)
		}
		emails = append(emails, e)
	}
	if err := rows.Err(); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "rows", err)
	}

	tx.Commit(ctx)
	return emails, nil
}

const addUserEmailSQL = `
INSERT INTO user_emails (id, user_id, email, is_primary)
VALUES ($1, $2, $3, false)
RETURNING %s`

func (r *pgRepo) AddUserEmail(ctx context.Context, tenantID, userID uuid.UUID, email string) (*domain.UserEmail, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	emailID := uuid.New()
	query := fmt.Sprintf(addUserEmailSQL, userEmailColumns)
	row := tx.QueryRow(ctx, query, emailID, userID, email)
	ue, err := scanUserEmail(row)
	if err != nil {
		if isDuplicateKey(err) {
			return nil, ggiderrors.AlreadyExists("email", email)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "add email", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit", err)
	}
	return ue, nil
}

const removeUserEmailSQL = `
DELETE FROM user_emails
WHERE user_id = $2 AND email = $3 AND is_primary = false
  AND user_id IN (SELECT id FROM users WHERE tenant_id = $1)`

func (r *pgRepo) RemoveUserEmail(ctx context.Context, tenantID, userID uuid.UUID, email string) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, removeUserEmailSQL, tenantID, userID, email)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "remove email", err)
	}
	if tag.RowsAffected() == 0 {
		return ggiderrors.New(ggiderrors.ErrInvalidArgument, "email not found or cannot remove primary email")
	}

	return tx.Commit(ctx)
}

const setPrimaryEmailSQL = `
UPDATE user_emails SET is_primary = (id = $3)
WHERE user_id = $2
  AND user_id IN (SELECT id FROM users WHERE tenant_id = $1)
RETURNING %s`

func (r *pgRepo) SetPrimaryEmail(ctx context.Context, tenantID, userID, emailID uuid.UUID) (*domain.UserEmail, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	// Update users.email to match new primary.
	query := fmt.Sprintf(setPrimaryEmailSQL, userEmailColumns)
	row := tx.QueryRow(ctx, query, tenantID, userID, emailID)
	ue, err := scanUserEmail(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("email", emailID.String())
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "set primary email", err)
	}

	// Also update users.email denormalised field.
	_, err = tx.Exec(ctx, `UPDATE users SET email = $3 WHERE id = $2 AND tenant_id = $1`,
		tenantID, userID, ue.Email)
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "sync user email", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit", err)
	}
	return ue, nil
}

func (r *pgRepo) GetUserByEmailID(ctx context.Context, tenantID, emailID uuid.UUID) (*domain.UserEmail, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`SELECT %s FROM user_emails WHERE id = $1 AND user_id IN (SELECT id FROM users WHERE tenant_id = $2)`, userEmailColumns)
	row := tx.QueryRow(ctx, query, emailID, tenantID)
	ue, err := scanUserEmail(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("email", emailID.String())
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get email", err)
	}

	tx.Commit(ctx)
	return ue, nil
}

// --- Email verification ---

const createVerificationTokenSQL = `
INSERT INTO email_verification_tokens (id, user_id, email_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING created_at`

func (r *pgRepo) CreateEmailVerificationToken(ctx context.Context, token *domain.EmailVerificationToken) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, token.TenantID); err != nil {
		return err
	}

	err = tx.QueryRow(ctx, createVerificationTokenSQL,
		token.ID, token.UserID, token.EmailID, token.TokenHash, token.ExpiresAt,
	).Scan(&token.CreatedAt)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "create verification token", err)
	}

	return tx.Commit(ctx)
}

const consumeVerificationTokenSQL = `
UPDATE email_verification_tokens
SET consumed_at = NOW()
WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > NOW()
RETURNING id, user_id, email_id, expires_at, consumed_at, created_at`

func (r *pgRepo) ConsumeEmailVerificationToken(ctx context.Context, tokenHash string) (*domain.EmailVerificationToken, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	// No RLS needed here — token is globally unique.
	var token domain.EmailVerificationToken
	err = tx.QueryRow(ctx, consumeVerificationTokenSQL, tokenHash).
		Scan(&token.ID, &token.UserID, &token.EmailID, &token.ExpiresAt, &token.ConsumedAt, &token.CreatedAt)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.New(ggiderrors.ErrInvalidArgument, "invalid or expired verification token")
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "consume token", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit", err)
	}
	return &token, nil
}

// --- External identities ---

const externalIdentityColumns = `id, user_id, provider, external_id, metadata, linked_at`

func scanExternalIdentity(row pgx.Row) (*domain.ExternalIdentity, error) {
	ei := &domain.ExternalIdentity{}
	var metadata []byte
	err := row.Scan(&ei.ID, &ei.UserID, &ei.Provider, &ei.ExternalID, &metadata, &ei.LinkedAt)
	if err != nil {
		return nil, err
	}
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &ei.Metadata); err != nil {
			return nil, fmt.Errorf("unmarshal external identity metadata: %w", err)
		}
	}
	return ei, nil
}

func (r *pgRepo) ListExternalIdentities(ctx context.Context, tenantID, userID uuid.UUID) ([]*domain.ExternalIdentity, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`SELECT %s FROM user_external_identities WHERE user_id = $1 ORDER BY linked_at DESC`, externalIdentityColumns)
	rows, err := tx.Query(ctx, query, userID)
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "list external identities", err)
	}
	defer rows.Close()

	var identities []*domain.ExternalIdentity
	for rows.Next() {
		ei, err := scanExternalIdentity(rows)
		if err != nil {
			return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "scan identity", err)
		}
		identities = append(identities, ei)
	}
	if err := rows.Err(); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "rows", err)
	}

	tx.Commit(ctx)
	return identities, nil
}

const linkExternalIdentitySQL = `
INSERT INTO user_external_identities (id, user_id, provider, external_id, metadata)
VALUES ($1, $2, $3, $4, $5)
RETURNING %s`

func (r *pgRepo) LinkExternalIdentity(ctx context.Context, ei *domain.ExternalIdentity) (*domain.ExternalIdentity, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, ei.TenantID); err != nil {
		return nil, err
	}

	if ei.ID == uuid.Nil {
		ei.ID = uuid.New()
	}
	query := fmt.Sprintf(linkExternalIdentitySQL, externalIdentityColumns)
	row := tx.QueryRow(ctx, query, ei.ID, ei.UserID, ei.Provider, ei.ExternalID, ei.MetadataJSON())
	result, err := scanExternalIdentity(row)
	if err != nil {
		if isDuplicateKey(err) {
			return nil, ggiderrors.AlreadyExists("external identity", ei.Provider+":"+ei.ExternalID)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "link identity", err)
	}
	result.TenantID = ei.TenantID

	if err := tx.Commit(ctx); err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "commit", err)
	}
	return result, nil
}

const unlinkExternalIdentitySQL = `
DELETE FROM user_external_identities
WHERE id = $3 AND user_id = $2
  AND user_id IN (SELECT id FROM users WHERE tenant_id = $1)`

func (r *pgRepo) UnlinkExternalIdentity(ctx context.Context, tenantID, userID, identityID uuid.UUID) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, unlinkExternalIdentitySQL, tenantID, userID, identityID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "unlink identity", err)
	}
	if tag.RowsAffected() == 0 {
		return ggiderrors.NotFound("external identity", identityID.String())
	}

	return tx.Commit(ctx)
}

const findExternalIdentitySQL = `
SELECT %s FROM user_external_identities
WHERE provider = $1 AND external_id = $2
LIMIT 1`

func (r *pgRepo) FindExternalIdentity(ctx context.Context, tenantID uuid.UUID, provider, externalID string) (*domain.ExternalIdentity, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(findExternalIdentitySQL, externalIdentityColumns)
	row := tx.QueryRow(ctx, query, provider, externalID)
	ei, err := scanExternalIdentity(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("external identity", provider+":"+externalID)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "find identity", err)
	}
	ei.TenantID = tenantID

	tx.Commit(ctx)
	return ei, nil
}

// escapeLikeWildcards escapes LIKE/ILIKE wildcard characters (% and _) and the
// escape character backslash in user-supplied search input. This prevents
// attackers from injecting % to match all records or _ to match single chars,
// which could cause information leakage or DoS via full-table scans.
func escapeLikeWildcards(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "%", "\\%")
	s = strings.ReplaceAll(s, "_", "\\_")
	return s
}

// userSearchPredicate builds the ListUsers search disjunction for the LIKE
// pattern bound at $argIdx.
//
// ESCAPE is part of a single LIKE/ILIKE expression (PostgreSQL grammar:
// `a_expr ILIKE a_expr ESCAPE a_expr`), so it has to follow each column. The
// previous form hung one ESCAPE after the closing parenthesis of the OR-group,
// which PostgreSQL rejects with "syntax error at or near \"ESCAPE\"" - every
// GET /api/v1/users/search?q=... answered 500 in production while the handler
// swallowed the error. TestUserSearchPredicate_PostgresParses runs the fragment
// against a real server.
func userSearchPredicate(argIdx int) string {
	col := func(name string) string {
		return fmt.Sprintf("%s ILIKE $%d ESCAPE '\\'", name, argIdx)
	}
	return "(" + strings.Join(
		[]string{col("username"), col("email"), col("display_name"), col("phone")},
		" OR ",
	) + ")"
}
