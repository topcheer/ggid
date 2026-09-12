package server

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// identityPolicyMapRepo provides PG persistence for identity-side policy stores.
// Covers: lifecycle_rules_store, review_campaigns_store
type identityPolicyMapRepo struct {
	pool *pgxpool.Pool
}

func newIdentityPolicyMapRepo(pool *pgxpool.Pool) *identityPolicyMapRepo {
	return &identityPolicyMapRepo{pool: pool}
}

// allowedTables is the allowlist of table names that can be used in queries.
// This prevents SQL injection via the table parameter (which is interpolated
// via fmt.Sprintf, not parameterized).
var allowedTables = map[string]bool{
	"review_campaigns_store":     true,
	"identity_attestations":      true,
	"identity_attribute_history": true,
	"identity_templates":         true,
	"identity_delegations":       true,
	// (#266 R108) the four below were created by EnsureSchema but missing
	// from this allowlist: Store silently returned nil (handlers reported
	// success while nothing was written) and List returned empty - the
	// fabricated-persistence family. Enabled together with tenant binding
	// at every Store site and tenant-scoped reads (see the handlers).
	"scim_targets":          true,
	"scim_sync_log":         true,
	"lifecycle_rules_store": true,
	"identity_did_registry": true,
}

func validTable(table string) bool {
	return allowedTables[table]
}

func (r *identityPolicyMapRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS lifecycle_rules_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_lifecycle_rules_tenant ON lifecycle_rules_store(tenant_id);
		CREATE TABLE IF NOT EXISTS review_campaigns_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_review_campaigns_tenant ON review_campaigns_store(tenant_id);
		CREATE TABLE IF NOT EXISTS identity_delegations (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS identity_attestations (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS identity_user_preferences (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS identity_attribute_history (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS identity_did_registry (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS identity_templates (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
	`)
	return err
}

func (r *identityPolicyMapRepo) Store(ctx context.Context, table, id string, data map[string]any) error {
	if r.pool == nil || !validTable(table) {
		return nil
	}
	if id == "" {
		id = uuid.New().String()
	}
	jsonData, _ := json.Marshal(data)
	_, err := r.pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s (id, data, created_at) VALUES ($1, $2, now())
		 ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, table), id, jsonData)
	return err
}

// StoreWithTenant (#259 R105) persists a tenant-bound row - the campaigns
// path previously left tenant_id NULL, making every campaign readable
// across tenants via List.
func (r *identityPolicyMapRepo) StoreWithTenant(ctx context.Context, table, id string, tenantID uuid.UUID, data map[string]any) error {
	if r.pool == nil || !validTable(table) {
		return nil
	}
	if id == "" {
		id = uuid.New().String()
	}
	jsonData, _ := json.Marshal(data)
	_, err := r.pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s (id, tenant_id, data, created_at) VALUES ($1, $2, $3, now())
		 ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data, tenant_id = EXCLUDED.tenant_id`, table), id, tenantID, jsonData)
	return err
}

// ListForTenant (#259 R105) returns only the caller tenant's rows (the
// generic List has no tenant predicate - fine for internal tables, a
// cross-tenant leak for tenant-scoped data like review campaigns).
func (r *identityPolicyMapRepo) ListForTenant(ctx context.Context, table string, tenantID uuid.UUID) ([]map[string]any, error) {
	if r.pool == nil || !validTable(table) {
		return []map[string]any{}, nil
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, data, created_at FROM %s WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT 200`, table), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id string
		var data []byte
		var created time.Time
		if err := rows.Scan(&id, &data, &created); err != nil {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		m["id"] = id
		m["created_at"] = created
		result = append(result, m)
	}
	return result, nil
}

func (r *identityPolicyMapRepo) List(ctx context.Context, table string) ([]map[string]any, error) {
	if r.pool == nil || !validTable(table) {
		return []map[string]any{}, nil
	}
	// (#248 R99) bound the scan: these list endpoints run on request paths and
	// several backing tables (scim_sync_log, identity_attestations, ...) grow
	// monotonically with no cleanup - an unbounded scan is a DoS lever.
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`SELECT id, data, created_at FROM %s ORDER BY created_at DESC LIMIT 200`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id string
		var data []byte
		var created time.Time
		if err := rows.Scan(&id, &data, &created); err != nil {
			continue
		}
		var m map[string]any
		json.Unmarshal(data, &m)
		m["id"] = id
		m["created_at"] = created
		result = append(result, m)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// DeleteWithTenant (#524 R304) tenant-scoped delete, mirroring the
// StoreWithTenant canon (#259 R105): the old bare Delete removed the row
// with that id in ANY tenant - a DID deactivation deleted other tenants'
// rows. Legacy rows written by plain Store have tenant_id NULL and are
// not matched (RowsAffected 0) - re-registration rebinds them.
func (r *identityPolicyMapRepo) DeleteWithTenant(ctx context.Context, table, id string, tenantID uuid.UUID) error {
	if r.pool == nil || !validTable(table) {
		return nil
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1 AND tenant_id = $2`, table), id, tenantID)
	return err
}

func (r *identityPolicyMapRepo) Delete(ctx context.Context, table, id string) error {
	if r.pool == nil || !validTable(table) {
		return nil
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table), id)
	return err
}

func (r *identityPolicyMapRepo) Get(ctx context.Context, table, id string) (map[string]any, error) {
	if r.pool == nil || !validTable(table) {
		return map[string]any{}, nil
	}
	var data []byte
	var created time.Time
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT data, created_at FROM %s WHERE id = $1`, table), id).Scan(&data, &created)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	json.Unmarshal(data, &m)
	m["id"] = id
	m["created_at"] = created
	return m, nil
}
