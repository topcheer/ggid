// Package repository implements data access for the OAuth Service using pgx/v5.
package repository

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log"
	"strings"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgClientRepo implements ClientRepository.
type pgClientRepo struct {
	pool *pgxpool.Pool
}

// NewPGClientRepository creates a new ClientRepository.
func NewPGClientRepository(pool *pgxpool.Pool) ClientRepository {
	return &pgClientRepo{pool: pool}
}

func setTenantRLS(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String())
	return err
}

func isDuplicateKey(err error) bool {
	var pgErr *pgconn.PgError
	return stderrors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isNoRows(err error) bool {
	return stderrors.Is(err, pgx.ErrNoRows)
}

const clientColumns = `
    id, tenant_id, client_id, client_secret_hash, name, type,
    grant_types, response_types, redirect_uris, scopes,
    token_endpoint_auth_method, metadata, enabled, created_at, updated_at,
    auth_methods`

func scanClient(row pgx.Row) (*domain.OAuthClient, error) {
	c := &domain.OAuthClient{}
	var (
		clientType    string
		grantTypes    []string
		responseTypes []string
		redirectURIs  []string
		scopes        []string
		metadata      []byte
		authMethod    string
		authMethods   []string
	)
	err := row.Scan(
		&c.ID, &c.TenantID, &c.ClientID, &c.ClientSecretHash, &c.Name, &clientType,
		&grantTypes, &responseTypes, &redirectURIs, &scopes,
		&authMethod, &metadata, &c.Enabled, &c.CreatedAt, &c.UpdatedAt,
		&authMethods,
	)
	if err != nil {
		return nil, err
	}
	c.Type = domain.ClientType(clientType)
	c.GrantTypes = grantTypes
	c.ResponseTypes = responseTypes
	c.RedirectURIs = redirectURIs
	c.Scopes = scopes
	c.TokenEndpointAuthMethod = authMethod
	c.AuthMethods = authMethods
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &c.Metadata); err != nil {
			log.Printf("[WARN] oauth pg_repo: failed to unmarshal metadata for client %s: %v", c.ClientID, err)
		} else if c.Metadata != nil {
			if desc, ok := c.Metadata["description"].(string); ok {
				c.Description = desc
			}
		}
	}
	return c, nil
}

// --- Client CRUD ---

const createClientSQL = `
INSERT INTO oauth_clients (id, tenant_id, client_id, client_secret_hash, name, type,
    grant_types, response_types, redirect_uris, scopes,
    token_endpoint_auth_method, metadata, enabled, auth_methods)
VALUES ($1, $2, $3, $4, $5, $6,
    COALESCE($7, '{authorization_code,refresh_token}'::text[]),
    COALESCE($8, '{code}'::text[]),
    COALESCE($9, '{}'::text[]),
    COALESCE($10, '{openid,profile,email}'::text[]),
    $11, $12, $13,
    COALESCE($14, '{password}'::text[]))
RETURNING created_at, updated_at`

func (r *pgClientRepo) CreateClient(ctx context.Context, client *domain.OAuthClient) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, client.TenantID); err != nil {
		return err
	}

	err = tx.QueryRow(ctx, createClientSQL,
		client.ID, client.TenantID, client.ClientID, client.ClientSecretHash,
		client.Name, string(client.Type),
		client.GrantTypes, client.ResponseTypes, client.RedirectURIs, client.Scopes,
		client.TokenEndpointAuthMethod, client.MetadataJSON(), client.Enabled,
		client.AuthMethods,
	).Scan(&client.CreatedAt, &client.UpdatedAt)

	if err != nil {
		if isDuplicateKey(err) {
			return ggiderrors.AlreadyExists("client", client.ClientID)
		}
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "create client", err)
	}
	return tx.Commit(ctx)
}

func (r *pgClientRepo) GetClientByID(ctx context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`SELECT %s FROM oauth_clients WHERE client_id = $1 AND tenant_id = $2`, clientColumns)
	row := tx.QueryRow(ctx, query, clientID, tenantID)
	client, err := scanClient(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("client", clientID)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "get client", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return client, nil
}

func (r *pgClientRepo) ListClients(ctx context.Context, tenantID uuid.UUID, pageSize, offset int) ([]*domain.OAuthClient, int, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, 0, err
	}

	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM oauth_clients WHERE tenant_id = $1`, tenantID).Scan(&total); err != nil {
		return nil, 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "count clients", err)
	}

	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	query := fmt.Sprintf(`SELECT %s FROM oauth_clients WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT $2 OFFSET $3`, clientColumns)
	rows, err := tx.Query(ctx, query, tenantID, pageSize, offset)
	if err != nil {
		return nil, 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "list clients", err)
	}
	defer rows.Close()

	var clients []*domain.OAuthClient
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "scan client", err)
		}
		clients = append(clients, c)
	}
	if err := rows.Err(); err != nil {
		tx.Rollback(ctx)
		return nil, 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "rows", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("commit: %w", err)
	}
	return clients, total, nil
}

// UpdateClientSecret (#228 R91) targeted single-column UPDATE - never
// reads back mutable fields, so no lost-update window and the rotated hash
// actually reaches PG (the generic UpdateClient SET clause omits
// client_secret_hash entirely).
func (r *pgClientRepo) UpdateClientSecret(ctx context.Context, tenantID uuid.UUID, clientID, expectedOldHash, newSecretHash string) error {
	// (#669 R58) optimistic concurrency: rotate verifies the old secret
	// against a read (service step 2) then writes - two concurrent admins
	// both passed verification against the SAME stored hash and the later
	// writer silently invalidated the earlier one's new secret. The AND
	// clause makes the read a guard: 0 rows with a known-existing client
	// means the hash moved underneath us.
	tag, err := r.pool.Exec(ctx, `
		UPDATE oauth_clients
		SET client_secret_hash = $4, updated_at = NOW()
		WHERE client_id = $2 AND tenant_id = $1 AND client_secret_hash = $3`,
		tenantID, clientID, expectedOldHash, newSecretHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Distinguish conflict from not-found with a cheap existence probe.
		var exists bool
		if err := r.pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM oauth_clients WHERE client_id = $2 AND tenant_id = $1)`,
			tenantID, clientID).Scan(&exists); err == nil && exists {
			return ErrSecretRotatedConflict
		}
		return ggiderrors.NotFound("client", clientID)
	}
	return nil
}

func (r *pgClientRepo) UpdateClient(ctx context.Context, tenantID uuid.UUID, clientID string, client *domain.OAuthClient) (*domain.OAuthClient, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`
		UPDATE oauth_clients SET
		    name = $3, redirect_uris = $4, scopes = $5, metadata = $6, enabled = $7,
		    grant_types = COALESCE($8, grant_types),
		    response_types = COALESCE($9, response_types),
		    token_endpoint_auth_method = COALESCE(NULLIF($10, ''), token_endpoint_auth_method),
		    auth_methods = COALESCE($11, auth_methods),
		    updated_at = NOW()
		WHERE client_id = $2 AND tenant_id = $1
		RETURNING %s`, clientColumns)

	// grant_types / response_types / token_endpoint_auth_method / auth_methods are
	// persisted too: the admin PUT and RFC 7592 handlers accept them, and before
	// this fix they were applied in memory and then silently dropped on write.
	row := tx.QueryRow(ctx, query, tenantID, clientID,
		client.Name, client.RedirectURIs, client.Scopes, client.MetadataJSON(), client.Enabled,
		client.GrantTypes, client.ResponseTypes, client.TokenEndpointAuthMethod, client.AuthMethods)

	updated, err := scanClient(row)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.NotFound("client", clientID)
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "update client", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return updated, nil
}

func (r *pgClientRepo) DeleteClient(ctx context.Context, tenantID uuid.UUID, clientID string) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, tenantID); err != nil {
		return err
	}

	// SECURITY: Resolve clientID (gcid_xxx format) to internal UUID id.
	// The token tables (refresh_tokens, oidc_refresh_tokens, oauth_authorization_codes,
	// oidc_id_tokens) store client_id as UUID referencing oauth_clients.id, NOT the
	// gcid_xxx string. Using the string directly in WHERE clauses causes type mismatch
	// and silent cascade cleanup failure, leaving orphaned tokens that remain usable.
	var internalClientID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM oauth_clients
		WHERE tenant_id = $1 AND (client_id = $2 OR id::text = $2)
	`, tenantID, clientID).Scan(&internalClientID)
	if err != nil {
		if isNoRows(err) {
			return ggiderrors.NotFound("client", clientID)
		}
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "resolve client id", err)
	}

	// SECURITY: Cascade cleanup — revoke/delete all tokens and codes for this client.
	// Use the resolved UUID id, not the gcid_xxx string.
	cleanupTables := []struct{ name, sql string }{
		{"refresh_tokens", `UPDATE refresh_tokens SET revoked_at = now() WHERE tenant_id = $1 AND client_id = $2 AND revoked_at IS NULL`},
		{"oidc_refresh_tokens", `UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND client_id = $2 AND revoked = false`},
		{"oauth_authorization_codes", `DELETE FROM oauth_authorization_codes WHERE tenant_id = $1 AND client_id = $2`},
		{"oidc_id_tokens", `DELETE FROM oidc_id_tokens WHERE tenant_id = $1 AND client_id = $2`},
	}
	for _, c := range cleanupTables {
		if _, err := tx.Exec(ctx, c.sql, tenantID, internalClientID); err != nil {
			// Best-effort: log but don't fail the delete
			log.Printf("DeleteClient: cascade cleanup failed table=%s err=%v", c.name, err)
		}
	}

	// Delete the client using the resolved UUID id (tenant-scoped for defense-in-depth)
	tag, err := tx.Exec(ctx, `
		DELETE FROM oauth_clients
		WHERE id = $1 AND tenant_id = $2
	`, internalClientID, tenantID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "delete client", err)
	}
	if tag.RowsAffected() == 0 {
		return ggiderrors.NotFound("client", clientID)
	}
	return tx.Commit(ctx)
}

// --- Authorization Code ---

type pgCodeRepo struct {
	pool *pgxpool.Pool
}

// NewPGAuthorizationCodeRepository creates a new AuthorizationCodeRepository.
func NewPGAuthorizationCodeRepository(pool *pgxpool.Pool) AuthorizationCodeRepository {
	return &pgCodeRepo{pool: pool}
}

const createCodeSQL = `
INSERT INTO oauth_authorization_codes
    (id, tenant_id, code_hash, client_id, user_id, redirect_uri, scope,
     code_challenge, code_challenge_method, nonce, expires_at, used)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, false)
RETURNING created_at`

func (r *pgCodeRepo) CreateCode(ctx context.Context, code *domain.AuthorizationCode) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	if err := setTenantRLS(ctx, tx, code.TenantID); err != nil {
		return err
	}

	err = tx.QueryRow(ctx, createCodeSQL,
		code.ID, code.TenantID, code.CodeHash, code.ClientID, code.UserID,
		code.RedirectURI, code.Scope, code.CodeChallenge, code.CodeChallengeMethod,
		code.Nonce, code.ExpiresAt,
	).Scan(&code.CreatedAt)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "create auth code", err)
	}
	return tx.Commit(ctx)
}

const consumeCodeSQL = `
UPDATE oauth_authorization_codes
SET used = true
WHERE code_hash = $1 AND used = false AND expires_at > NOW()
RETURNING id, tenant_id, client_id, user_id, redirect_uri, scope,
          code_challenge, code_challenge_method, nonce, expires_at, created_at`

func (r *pgCodeRepo) ResolveTenantFromCode(ctx context.Context, codeHash string) (uuid.UUID, error) {
	var tenantID uuid.UUID
	err := r.pool.QueryRow(ctx, `SELECT tenant_id FROM oauth_authorization_codes
		WHERE code_hash = $1 AND used = false AND expires_at > NOW()`, codeHash).Scan(&tenantID)
	if err != nil {
		return uuid.Nil, err
	}
	return tenantID, nil
}

func (r *pgCodeRepo) ConsumeCode(ctx context.Context, codeHash string) (*domain.AuthorizationCode, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "begin tx", err)
	}
	defer tx.Rollback(ctx)

	// No RLS — code is globally unique via hash.
	code := &domain.AuthorizationCode{}
	err = tx.QueryRow(ctx, consumeCodeSQL, codeHash).
		Scan(&code.ID, &code.TenantID, &code.ClientID, &code.UserID,
			&code.RedirectURI, &code.Scope, &code.CodeChallenge,
			&code.CodeChallengeMethod, &code.Nonce, &code.ExpiresAt, &code.CreatedAt)
	if err != nil {
		if isNoRows(err) {
			return nil, ggiderrors.New(ggiderrors.ErrInvalidArgument, "invalid or expired authorization code")
		}
		return nil, ggiderrors.Wrap(ggiderrors.ErrInternal, "consume code", err)
	}
	code.CodeHash = codeHash
	return code, tx.Commit(ctx)
}

// --- ID Token Audit ---

type pgIDTokenRepo struct {
	pool *pgxpool.Pool
}

// NewPGIDTokenRepository creates a new IDTokenRepository.
func NewPGIDTokenRepository(pool *pgxpool.Pool) IDTokenRepository {
	return &pgIDTokenRepo{pool: pool}
}

func (r *pgIDTokenRepo) RecordIDToken(ctx context.Context, record *domain.IDTokenRecord) error {
	claimsJSON, _ := json.Marshal(record.Claims)
	_, err := r.pool.Exec(ctx, `
		INSERT INTO oidc_id_tokens (id, jti, user_id, client_id, tenant_id, scope, claims, expires_at, issued_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		record.ID, record.JTI, record.UserID, record.ClientID, record.TenantID,
		record.Scope, claimsJSON, record.ExpiresAt, record.IssuedAt)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "record id token", err)
	}
	return nil
}

// Unused import guard
var _ = time.Now

func (r *pgIDTokenRepo) GetRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (*domain.RefreshTokenRecord, error) {
	const cols = `id, tenant_id, user_id, client_id, token_hash, scope, expires_at, revoked, used, COALESCE(family_id, ''), created_at, COALESCE(session_id, '00000000-0000-0000-0000-000000000000')`
	const from = ` FROM oidc_refresh_tokens WHERE (tenant_id = $1 OR $1 = '00000000-0000-0000-0000-000000000000') AND token_hash = $2`
	// used_at tells a token a rotation consumed from one a revocation merely
	// marked used; the service reads it to tell a spent root token's chain from
	// a token that never rotated. A database without the column hands out no
	// UsedAt.
	var rec domain.RefreshTokenRecord
	var scopeStr string
	err := r.pool.QueryRow(ctx, `SELECT `+cols+`, used_at`+from, tenantID, tokenHash).
		Scan(&rec.ID, &rec.TenantID, &rec.UserID, &rec.ClientID, &rec.TokenHash, &scopeStr, &rec.ExpiresAt, &rec.Revoked, &rec.Used, &rec.FamilyID, &rec.CreatedAt, &rec.SessionID, &rec.UsedAt)
	if err != nil && isUndefinedColumn(err) {
		err = r.pool.QueryRow(ctx, `SELECT `+cols+from, tenantID, tokenHash).
			Scan(&rec.ID, &rec.TenantID, &rec.UserID, &rec.ClientID, &rec.TokenHash, &scopeStr, &rec.ExpiresAt, &rec.Revoked, &rec.Used, &rec.FamilyID, &rec.CreatedAt, &rec.SessionID)
	}
	if err != nil {
		return nil, ggiderrors.Wrap(ggiderrors.ErrNotFound, "refresh token not found", err)
	}
	rec.Scope = strings.Fields(scopeStr)
	return &rec, nil
}

func (r *pgIDTokenRepo) RevokeRefreshTokensByUserClient(ctx context.Context, tenantID, userID, clientID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND user_id = $2 AND client_id = $3 AND revoked = false`, tenantID, userID, clientID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "revoke refresh tokens by user+client", err)
	}
	return nil
}

func (r *pgIDTokenRepo) RevokeAllRefreshTokens(ctx context.Context, tenantID, clientID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND client_id = $2`, tenantID, clientID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "revoke all refresh tokens", err)
	}
	return nil
}

func (r *pgIDTokenRepo) StoreRefreshToken(ctx context.Context, record *domain.RefreshTokenRecord) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO oidc_refresh_tokens (id, tenant_id, user_id, client_id, token_hash, scope, expires_at, revoked, used, created_at, family_id, session_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, false, false, $8, NULLIF($9, ''), NULLIF($10::uuid, '00000000-0000-0000-0000-000000000000'::uuid))`,
		record.ID, record.TenantID, record.UserID, record.ClientID, record.TokenHash,
		strings.Join(record.Scope, " "), record.ExpiresAt, record.CreatedAt, record.FamilyID, record.SessionID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "store refresh token", err)
	}
	return nil
}

// RevokeRefreshTokensByFamily revokes every refresh token in a rotation
// family (RFC 6749 §10.4 reuse response). It satisfies the service-layer
// FamilyRevoker interface via type assertion.
func (r *pgIDTokenRepo) RevokeRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND family_id = $2`, tenantID, familyID)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "revoke refresh token family", err)
	}
	return nil
}

func (r *pgIDTokenRepo) RevokeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) error {
	// A nil tenantID means "revoke by hash only" (used by RFC 7009 RevokeToken,
	// which has no tenant context). The token hash is a SHA-256 of a
	// high-entropy random token, so matching by hash alone is safe.
	_, err := r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true, used = true WHERE (tenant_id = $1 OR $1 = '00000000-0000-0000-0000-000000000000') AND token_hash = $2`, tenantID, tokenHash)
	if err != nil {
		return ggiderrors.Wrap(ggiderrors.ErrInternal, "revoke refresh token", err)
	}
	return nil
}

// ConsumeRefreshToken atomically marks a refresh token used+revoked only when
// it is currently unused and unrevoked. The conditional UPDATE makes rotation
// race-safe: exactly one concurrent request wins; losers get consumed=false
// and must be treated as token reuse (RFC 6749 §10.4).
func (r *pgIDTokenRepo) ConsumeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (bool, error) {
	// used_at starts the refresh replay grace (ClaimRefreshReplay). A database
	// without the column yet must not stop rotating: fall back to the former
	// statement; such a token has no UsedAt and simply gets no grace.
	tag, err := r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true, used = true, used_at = now() WHERE tenant_id = $1 AND token_hash = $2 AND used = false AND revoked = false`, tenantID, tokenHash)
	if err != nil && isUndefinedColumn(err) {
		log.Printf("oauth: oidc_refresh_tokens has no used_at column yet (migration 086) - rotating without the refresh replay grace")
		tag, err = r.pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET revoked = true, used = true WHERE tenant_id = $1 AND token_hash = $2 AND used = false AND revoked = false`, tenantID, tokenHash)
	}
	if err != nil {
		return false, ggiderrors.Wrap(ggiderrors.ErrInternal, "consume refresh token", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimRefreshReplay is the refresh replay grace's atomic yes
// (service/grant_refresh.go, step 5): it marks the token replayed - once -
// when a rotation consumed it at most grace ago, and reports when that
// happened. One statement decides, with the database's own clock for both
// the consume and the window, so exactly one concurrent replay wins and no
// application clock is involved. used_at IS NOT NULL keeps out every token
// that no rotation consumed (revoked by RFC 7009 or a family sweep) and every
// row consumed before the column existed; replayed_at IS NULL keeps out a
// second replay; and the family must still hold a live token - the successor
// of the lost rotation. Once anything revoked it (a logout of every session,
// a family sweep, the theft response), there is no lost answer to make good.
func (r *pgIDTokenRepo) ClaimRefreshReplay(ctx context.Context, tenantID uuid.UUID, tokenHash, familyID string, grace time.Duration) (bool, time.Time, error) {
	var usedAt time.Time
	err := r.pool.QueryRow(ctx, `
		UPDATE oidc_refresh_tokens SET replayed_at = now()
		WHERE tenant_id = $1 AND token_hash = $2 AND used = true AND replayed_at IS NULL
		  AND used_at IS NOT NULL AND used_at >= now() - make_interval(secs => $3)
		  AND EXISTS (SELECT 1 FROM oidc_refresh_tokens s
		              WHERE s.tenant_id = $1 AND s.family_id = $4 AND s.revoked = false)
		RETURNING used_at`, tenantID, tokenHash, grace.Seconds(), familyID).Scan(&usedAt)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return false, time.Time{}, nil
	}
	if err != nil {
		// Without the columns there is no grace to give: not a claim, so the
		// caller answers theft as it did before the grace existed.
		if isUndefinedColumn(err) {
			log.Printf("oauth: oidc_refresh_tokens has no used_at / replayed_at columns yet (migration 086) - no refresh replay grace")
			return false, time.Time{}, nil
		}
		return false, time.Time{}, ggiderrors.Wrap(ggiderrors.ErrInternal, "claim refresh replay", err)
	}
	return true, usedAt, nil
}

// CountLiveRefreshTokensByFamily reports how many refresh tokens of the
// family are not revoked (the service's FamilyLiveness capability).
func (r *pgIDTokenRepo) CountLiveRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) (int, error) {
	var n int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM oidc_refresh_tokens WHERE tenant_id = $1 AND family_id = $2 AND revoked = false`, tenantID, familyID).Scan(&n); err != nil {
		return 0, ggiderrors.Wrap(ggiderrors.ErrInternal, "count live refresh tokens of family", err)
	}
	return n, nil
}

// isUndefinedColumn reports PostgreSQL's 42703 (undefined_column).
func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return stderrors.As(err, &pgErr) && pgErr.Code == "42703"
}
