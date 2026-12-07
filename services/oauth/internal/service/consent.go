package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ggid/ggid/pkg/rls"
)

// --- Consent Persistence (OIDC Core §13) ---
//
// The backing table is MIGRATION-OWNED. Canonical DDL:
// deploy/migrations/029_consent_management.sql (first owner; also re-declared
// idempotently by 050_missing_feature_tables.sql, which omits
// created_at/updated_at). Columns this store relies on:
//
//	id UUID PK, tenant_id UUID NOT NULL, user_id TEXT NOT NULL,
//	client_id TEXT NOT NULL DEFAULT '', purpose TEXT NOT NULL,
//	scopes TEXT[] NOT NULL DEFAULT '{}', status TEXT NOT NULL DEFAULT 'active',
//	policy_version TEXT NOT NULL DEFAULT '1.0',
//	granted_at TIMESTAMPTZ NOT NULL DEFAULT now(), expires_at TIMESTAMPTZ NULL,
//	withdrawn_at TIMESTAMPTZ NULL, withdrawn_reason TEXT NULL
//
// status values: 'active' | 'withdrawn' | 'expired'. user_id is TEXT (the
// identity service's GDPR registry stores free-text ids there) and expires_at
// is NULLABLE (= no expiry): every statement passes the user id as text and
// scans expires_at into *time.Time. created_at/updated_at exist only in the
// 029 shape and are deliberately never referenced.
//
// The identity service's consent registry (consent_registry_handler.go) writes
// the same table under policy purposes; authorize grants are tagged with
// ConsentPurposeOAuthAuthorize so the two writers stay distinguishable.

// ConsentPurposeOAuthAuthorize is the consent_records.purpose under which
// /oauth/authorize records the scopes a user granted to an OAuth client.
const ConsentPurposeOAuthAuthorize = "oauth_authorize"

// ConsentRecord stores a user's consent for a client's granted scopes.
type ConsentRecord struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
	ClientID  string
	Scopes    []string
	GrantedAt time.Time
	ExpiresAt *time.Time // nil = no expiry (expires_at IS NULL)
}

// ConsentStore persists the remembered grant /oauth/authorize consults before
// asking the user for consent again.
type ConsentStore interface {
	// Get returns the active, unexpired grant for (tenant, user, client) with
	// Scopes = union over all active rows, or (nil, nil) when none exists.
	// Infrastructure errors are returned as errors - callers must fail safe
	// (ask for consent) while the error stays observable in their logs.
	Get(ctx context.Context, tenantID, userID uuid.UUID, clientID string) (*ConsentRecord, error)
	// Save records the newly granted scopes as the UNION with the active
	// grant (standard OAuth: a re-approval never silently drops previously
	// granted scopes, and no scope the user did not just grant is added).
	Save(ctx context.Context, record *ConsentRecord) error
	// Delete withdraws every active grant for (tenant, user, client).
	Delete(ctx context.Context, tenantID, userID uuid.UUID, clientID string) error
	// Withdraw withdraws the grant identified by key (consent_records.id or
	// client_id). A non-empty scope removes only that scope - rows left with
	// no scope, and on a full withdrawal every matching row, become
	// 'withdrawn'.
	Withdraw(ctx context.Context, tenantID, userID uuid.UUID, key, scope string) error
	// EnsureSchema applies the migration-identical DDL only when
	// consent_records does not exist yet (dev/test); on a migrated database
	// it runs no DDL at all.
	EnsureSchema(ctx context.Context) error
}

// --- PostgreSQL ConsentStore implementation ---

// pgConsentStore persists consent records to PostgreSQL.
// Falls back to no-op when pool is nil (test/dev mode without DB).
type pgConsentStore struct {
	pool *pgxpool.Pool
}

// NewPGConsentStore creates a PostgreSQL-backed consent store.
func NewPGConsentStore(pool *pgxpool.Pool) ConsentStore {
	return &pgConsentStore{pool: pool}
}

func consentKey(tenantID uuid.UUID, userID uuid.UUID, clientID string) string {
	return fmt.Sprintf("%s:%s:%s", tenantID, userID, clientID)
}

// consentSchemaDDL mirrors deploy/migrations/029_consent_management.sql for the
// consent_records table and its indexes (plus the tenant/user/client/status
// index from 050). Every column an index references is declared in the same
// CREATE TABLE, so the statement can never fail on a migration-created table
// (CREATE ... IF NOT EXISTS is a catalog no-op there) and can never create a
// table its own index would not fit.
const consentSchemaDDL = `
	CREATE TABLE IF NOT EXISTS consent_records (
		id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		tenant_id        UUID NOT NULL,
		user_id          TEXT NOT NULL,
		client_id        TEXT NOT NULL DEFAULT '',
		purpose          TEXT NOT NULL,
		scopes           TEXT[] NOT NULL DEFAULT '{}',
		status           TEXT NOT NULL DEFAULT 'active',
		policy_version   TEXT NOT NULL DEFAULT '1.0',
		granted_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
		expires_at       TIMESTAMPTZ,
		withdrawn_at     TIMESTAMPTZ,
		withdrawn_reason TEXT,
		created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
		updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
	);
	CREATE INDEX IF NOT EXISTS idx_consent_tenant_user ON consent_records(tenant_id, user_id);
	CREATE INDEX IF NOT EXISTS idx_consent_status ON consent_records(tenant_id, status);
	CREATE INDEX IF NOT EXISTS idx_consent_client ON consent_records(client_id, user_id);
	CREATE INDEX IF NOT EXISTS idx_consent_records_tenant_user_client
		ON consent_records(tenant_id, user_id, client_id, status);`

// The statements below are named so tests can pin their shape against the
// migration schema (consent_test.go): user_id compared as TEXT, status
// filtered on 'active', expires_at honoured, withdrawn_* columns used.
const consentSelectSQL = `
	SELECT id, tenant_id, user_id, client_id, scopes, granted_at, expires_at
	FROM consent_records
	WHERE tenant_id=$1 AND user_id=$2::text AND client_id=$3
	  AND status='active' AND (expires_at IS NULL OR expires_at > now())
	ORDER BY granted_at DESC`

// consentUpdateSQL unions the newly granted scopes into the active row.
const consentUpdateSQL = `
	UPDATE consent_records
	SET scopes = ARRAY(SELECT DISTINCT s FROM unnest(scopes || $5::text[]) AS s),
	    granted_at = now(),
	    expires_at = $6
	WHERE tenant_id=$1 AND user_id=$2::text AND client_id=$3
	  AND purpose=$4 AND status='active'
	RETURNING id, scopes`

const consentInsertSQL = `
	INSERT INTO consent_records
	    (id, tenant_id, user_id, client_id, purpose, scopes, status, policy_version, granted_at, expires_at)
	VALUES ($1, $2, $3::text, $4, $5, $6, 'active', '1.0', now(), $7)
	RETURNING id, scopes`

const consentWithdrawByClientSQL = `
	UPDATE consent_records
	SET status='withdrawn', withdrawn_at=now(), withdrawn_reason=NULLIF($4, '')
	WHERE tenant_id=$1 AND user_id=$2::text AND client_id=$3 AND status='active'`

// consentNarrowScopeSQL drops one scope from the matching active rows.
const consentNarrowScopeSQL = `
	UPDATE consent_records
	SET scopes = array_remove(scopes, $4)
	WHERE tenant_id=$1 AND user_id=$2::text AND status='active'
	  AND (id::text=$3 OR client_id=$3) AND $4 = ANY(scopes)`

// consentWithdrawByKeySQL withdraws the matching rows: all of them on a full
// withdrawal ($5 = ”), otherwise only those left without any scope.
const consentWithdrawByKeySQL = `
	UPDATE consent_records
	SET status='withdrawn', withdrawn_at=now(), withdrawn_reason=$4
	WHERE tenant_id=$1 AND user_id=$2::text AND status='active'
	  AND (id::text=$3 OR client_id=$3) AND ($5 = '' OR cardinality(scopes) = 0)`

// consentSchemaProbeSQL checks the catalog (not subject to RLS) for the
// migration-owned table.
const consentSchemaProbeSQL = `SELECT to_regclass('public.consent_records') IS NOT NULL`

// EnsureSchema never touches a table the migrations own: when
// consent_records already exists no DDL runs at all, so startup cannot fail
// on it (no index creation, no privilege requirement). Only a database
// without the migrations (dev/test) gets the migration-identical DDL.
func (s *pgConsentStore) EnsureSchema(ctx context.Context) error {
	if s.pool == nil {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, consentSchemaProbeSQL).Scan(&exists); err != nil {
		return fmt.Errorf("consent store schema probe: %w", err)
	}
	if exists {
		return nil
	}
	_, err := s.pool.Exec(ctx, consentSchemaDDL)
	return err
}

// Get returns the active, unexpired grant for (tenant, user, client).
//
// Legacy rows written with tenant_id = uuid.Nil are deliberately NOT merged
// (unlike the consent/list view): a tenant-less grant must never satisfy a
// tenant-scoped authorize request. Every error is returned so the caller can
// log it and ask for consent (fail safe), never silently treated as "found".
func (s *pgConsentStore) Get(ctx context.Context, tenantID, userID uuid.UUID, clientID string) (*ConsentRecord, error) {
	if s.pool == nil {
		return nil, nil
	}
	if tenantID == uuid.Nil || userID == uuid.Nil || clientID == "" {
		return nil, nil
	}
	rows, err := rls.WithTenantQuery(ctx, s.pool, consentSelectSQL, tenantID, userID.String(), clientID)
	if err != nil {
		return nil, fmt.Errorf("consent store get: %w", err)
	}
	defer rows.Close()

	var rec *ConsentRecord
	seen := make(map[string]bool)
	for rows.Next() {
		var (
			id, tid   uuid.UUID
			uid, cid  string
			scopes    []string
			grantedAt time.Time
			expiresAt *time.Time
		)
		if err := rows.Scan(&id, &tid, &uid, &cid, &scopes, &grantedAt, &expiresAt); err != nil {
			return nil, fmt.Errorf("consent store get: scan: %w", err)
		}
		parsedUID, err := uuid.Parse(uid)
		if err != nil {
			// Not an authorize grant (the registry stores free-text user
			// ids under other purposes): cannot be the requested user.
			continue
		}
		if rec == nil {
			rec = &ConsentRecord{ID: id, TenantID: tid, UserID: parsedUID, ClientID: cid, GrantedAt: grantedAt, ExpiresAt: expiresAt}
		}
		if grantedAt.After(rec.GrantedAt) {
			rec.GrantedAt, rec.ID = grantedAt, id
		}
		// Conservative: the merged grant expires with its soonest-expiring part.
		if expiresAt != nil && (rec.ExpiresAt == nil || expiresAt.Before(*rec.ExpiresAt)) {
			rec.ExpiresAt = expiresAt
		}
		for _, sc := range scopes {
			if sc != "" && !seen[sc] {
				seen[sc] = true
				rec.Scopes = append(rec.Scopes, sc)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("consent store get: %w", err)
	}
	return rec, nil
}

// Save records record.Scopes as the union with the active grant for the same
// (tenant, user, client) and writes the union back into record.Scopes.
func (s *pgConsentStore) Save(ctx context.Context, record *ConsentRecord) error {
	if s.pool == nil {
		return nil
	}
	if record == nil || record.TenantID == uuid.Nil || record.UserID == uuid.Nil || record.ClientID == "" {
		return nil
	}
	granted := dedupeScopes(record.Scopes)
	if len(granted) == 0 {
		return nil // nothing the user actually granted: never remember anything
	}
	if record.GrantedAt.IsZero() {
		record.GrantedAt = time.Now().UTC()
	}

	// One transaction so UPDATE-then-INSERT is atomic under the tenant's RLS.
	tx, err := rls.BeginTxWithTenant(ctx, s.pool)
	if err != nil {
		return fmt.Errorf("consent store save: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var (
		id    uuid.UUID
		union []string
	)
	err = tx.QueryRow(ctx, consentUpdateSQL,
		record.TenantID, record.UserID.String(), record.ClientID, ConsentPurposeOAuthAuthorize, granted, record.ExpiresAt,
	).Scan(&id, &union)
	if errors.Is(err, pgx.ErrNoRows) {
		id = record.ID
		if id == uuid.Nil {
			id = uuid.New()
		}
		err = tx.QueryRow(ctx, consentInsertSQL,
			id, record.TenantID, record.UserID.String(), record.ClientID, ConsentPurposeOAuthAuthorize, granted, record.ExpiresAt,
		).Scan(&id, &union)
	}
	if err != nil {
		return fmt.Errorf("consent store save: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("consent store save: commit: %w", err)
	}
	record.ID, record.Scopes = id, union
	return nil
}

// Delete withdraws every active grant for (tenant, user, client).
func (s *pgConsentStore) Delete(ctx context.Context, tenantID, userID uuid.UUID, clientID string) error {
	if s.pool == nil {
		return nil
	}
	if tenantID == uuid.Nil || userID == uuid.Nil || clientID == "" {
		return nil
	}
	if _, err := rls.WithTenantExec(ctx, s.pool, consentWithdrawByClientSQL,
		tenantID, userID.String(), clientID, "user_revoked"); err != nil {
		return fmt.Errorf("consent store delete: %w", err)
	}
	return nil
}

// Withdraw withdraws the grant identified by key (consent_records.id or
// client_id), narrowed to one scope when scope is non-empty.
func (s *pgConsentStore) Withdraw(ctx context.Context, tenantID, userID uuid.UUID, key, scope string) error {
	if s.pool == nil {
		return nil
	}
	if tenantID == uuid.Nil || userID == uuid.Nil || key == "" {
		return nil
	}
	reason := "user_revoked"
	if scope != "" {
		reason = "scope:" + scope
		if _, err := rls.WithTenantExec(ctx, s.pool, consentNarrowScopeSQL,
			tenantID, userID.String(), key, scope); err != nil {
			return fmt.Errorf("consent store withdraw: %w", err)
		}
	}
	if _, err := rls.WithTenantExec(ctx, s.pool, consentWithdrawByKeySQL,
		tenantID, userID.String(), key, reason, scope); err != nil {
		return fmt.Errorf("consent store withdraw: %w", err)
	}
	return nil
}

// --- Pure helpers shared with the authorize handler ---

// ConsentCoversScopes reports whether granted contains every requested scope.
// Exact, case-sensitive matching per RFC 6749 §3.3 - no wildcard grant.
func ConsentCoversScopes(granted, requested []string) bool {
	if len(requested) == 0 {
		return false
	}
	set := make(map[string]bool, len(granted))
	for _, g := range granted {
		set[g] = true
	}
	for _, r := range requested {
		if !set[r] {
			return false
		}
	}
	return true
}

// GrantedConsentScopes returns the subset of requested scopes the authorize
// path actually grants: the intersection with the client's registered scopes
// (when it has any) minus privileged scopes - mirroring
// CreateAuthorizationCode (intersectScopes + FilterSafeScopes). Only these may
// be remembered; the role keys the server injects at token time never are.
func GrantedConsentScopes(requested, clientScopes []string) []string {
	if len(clientScopes) > 0 {
		requested = intersectScopes(requested, clientScopes)
	}
	return FilterSafeScopes(requested)
}

func dedupeScopes(scopes []string) []string {
	seen := make(map[string]bool, len(scopes))
	out := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		if sc == "" || seen[sc] {
			continue
		}
		seen[sc] = true
		out = append(out, sc)
	}
	return out
}

// --- Distributed Token Revocation (RFC 7009) ---

// RevocationStore is an interface for distributed token revocation.
type RevocationStore interface {
	Revoke(ctx context.Context, tokenID string, expiresAt time.Time) error
	IsRevoked(ctx context.Context, tokenID string) bool
}

// --- In-memory RevocationStore (wraps sync.Map for interface compat) ---
// Note: This is acceptable for revocation since revoked tokens are short-lived
// (they expire when the original token would have expired). PG-backed

