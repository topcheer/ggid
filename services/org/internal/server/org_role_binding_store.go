package httpserver

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// (#578 R27) org role bindings were persisted ONLY in a process-local
// sync.Map: restart wiped every grant, replicas diverged, and the 201
// Created contract implied a durable resource. This store is the durable
// replacement (migration 069).

// ErrRoleBindingStoreUnavailable marks writes on an unwired backend.
// Reads degrade to honest empty instead (R278 convention).
var ErrRoleBindingStoreUnavailable = errors.New("role binding store unavailable")

// OrgRoleBindingStore persists org-scoped role bindings.
type OrgRoleBindingStore interface {
	Create(ctx context.Context, tenantID, orgID uuid.UUID, b *OrgRoleBinding) error
	List(ctx context.Context, tenantID, orgID uuid.UUID, userID, roleID string) ([]*OrgRoleBinding, error)
	// Delete removes the binding only when it belongs to (tenant, org).
	// Returns false when no row matched (caller maps to 404) - the SQL
	// predicate replaces R170's Load->verify->CompareAndDelete dance with
	// an atomic WHERE.
	Delete(ctx context.Context, tenantID, orgID uuid.UUID, bindingID string) (bool, error)
	EnsureSchema(ctx context.Context) error
}

// OrgRoleBindingPGStore is the production PostgreSQL implementation.
type OrgRoleBindingPGStore struct {
	pool *pgxpool.Pool
}

func NewOrgRoleBindingPGStore(pool *pgxpool.Pool) *OrgRoleBindingPGStore {
	return &OrgRoleBindingPGStore{pool: pool}
}

// EnsureSchema is idempotent (mirrors migration 069 for dev boots).
func (s *OrgRoleBindingPGStore) EnsureSchema(ctx context.Context) error {
	if s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS org_role_bindings (
			id         UUID PRIMARY KEY,
			tenant_id  UUID NOT NULL,
			org_id     UUID NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
			user_id    UUID NOT NULL,
			role_id    UUID NOT NULL,
			created_by TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_org_role_bindings_tenant     ON org_role_bindings(tenant_id);
		CREATE INDEX IF NOT EXISTS idx_org_role_bindings_tenant_org ON org_role_bindings(tenant_id, org_id);
		CREATE INDEX IF NOT EXISTS idx_org_role_bindings_org        ON org_role_bindings(org_id);
		ALTER TABLE org_role_bindings ENABLE ROW LEVEL SECURITY;
		ALTER TABLE org_role_bindings FORCE  ROW LEVEL SECURITY;
		DROP POLICY IF EXISTS tenant_isolation ON org_role_bindings;
		CREATE POLICY tenant_isolation ON org_role_bindings
			USING (tenant_id = current_setting('app.tenant_id', true)::uuid);`)
	return err
}

func (s *OrgRoleBindingPGStore) Create(ctx context.Context, tenantID, orgID uuid.UUID, b *OrgRoleBinding) error {
	if s.pool == nil {
		return ErrRoleBindingStoreUnavailable
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO org_role_bindings (id, tenant_id, org_id, user_id, role_id, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		b.ID, tenantID, orgID, b.UserID, b.RoleID, b.CreatedBy, b.CreatedAt)
	return err
}

func (s *OrgRoleBindingPGStore) List(ctx context.Context, tenantID, orgID uuid.UUID, userID, roleID string) ([]*OrgRoleBinding, error) {
	if s.pool == nil {
		return []*OrgRoleBinding{}, nil // degraded read: honest empty
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, org_id, user_id, role_id, created_at, created_by
		FROM org_role_bindings
		WHERE tenant_id = $1 AND org_id = $2
		  AND ($3::uuid IS NULL OR user_id  = $3::uuid)
		  AND ($4::uuid IS NULL OR role_id  = $4::uuid)
		ORDER BY created_at DESC
		LIMIT 500`,
		tenantID, orgID, nilIfEmpty(userID), nilIfEmpty(roleID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*OrgRoleBinding{}
	for rows.Next() {
		var b OrgRoleBinding
		var id, org, user, role uuid.UUID
		var created time.Time
		if err := rows.Scan(&id, &org, &user, &role, &created, &b.CreatedBy); err != nil {
			return nil, err
		}
		b.ID, b.OrgID, b.UserID, b.RoleID, b.CreatedAt = id.String(), org.String(), user.String(), role.String(), created
		out = append(out, &b)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return out, nil
}

func (s *OrgRoleBindingPGStore) Delete(ctx context.Context, tenantID, orgID uuid.UUID, bindingID string) (bool, error) {
	if s.pool == nil {
		return false, ErrRoleBindingStoreUnavailable
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM org_role_bindings WHERE id = $1 AND tenant_id = $2 AND org_id = $3`,
		bindingID, tenantID, orgID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// nilIfEmpty converts an optional filter string to a nullable uuid param.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
