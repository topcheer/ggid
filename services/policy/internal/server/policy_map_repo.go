package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// policyMapRepo provides PG persistence for policy-side in-memory stores.
// Covers: conditional_access_store, access_requests_store,
// access_optimization_store, auto_assignments_store
type policyMapRepo struct {
	pool *pgxpool.Pool
}

func NewPolicyMapRepo(pool *pgxpool.Pool) *policyMapRepo {
	return &policyMapRepo{pool: pool}
}

func (r *policyMapRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS conditional_access_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_cond_access_tenant ON conditional_access_store(tenant_id);
		CREATE TABLE IF NOT EXISTS access_requests_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_access_req_tenant ON access_requests_store(tenant_id);
		CREATE TABLE IF NOT EXISTS access_optimization_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS auto_assignments_store (
			id TEXT PRIMARY KEY, tenant_id UUID,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS policy_delegated_admins (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_abac_groups (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_permission_boundaries (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_certifications (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_campaign_results (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_bundles (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_approvals (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_snapshots (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_resource_tags (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS policy_inheritance (id TEXT PRIMARY KEY, tenant_id UUID, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
	`)
	return err
}

// isValidIdentifier validates that a string is a safe SQL identifier
// (table name). Only allows lowercase letters, digits, and underscores.
func isValidIdentifier(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for _, c := range s {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func (r *policyMapRepo) Store(ctx context.Context, table, id string, data map[string]any) error {
	if r.pool == nil {
		// (#156 R62) a pool-less policy service used to report success for
		// every write while discarding the data (and List returned empty) -
		// fabricated success. Surface the unavailability so handlers can 503.
		return fmt.Errorf("policy store unavailable: no database configured")
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
	}
	if id == "" {
		id = uuid.New().String()
	}
	jsonData, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal data: %w", err)
	}
	// Extract tenant_id from data payload so the tenant_id column is populated.
	// This enables WHERE tenant_id = $1 filtering by the oauth service.
	var tenantID any
	if v, ok := data["tenant_id"]; ok {
		tenantID = v
	}
	_, err = r.pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s (id, tenant_id, data, created_at) VALUES ($1, $2, $3, now())
		 ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data, tenant_id = EXCLUDED.tenant_id`, table), id, tenantID, jsonData)
	return err
}

func (r *policyMapRepo) List(ctx context.Context, table string) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	if !isValidIdentifier(table) {
		return nil, fmt.Errorf("invalid table name")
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
			// (#872 R70) silently skipping a row truncates policy lists.
			return nil, err
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			// (#872 R70) corrupt payload must surface, not truncate the list.
			return nil, fmt.Errorf("corrupt %s row %s: %w", table, id, err)
		}
		m["id"] = id
		m["created_at"] = created
		result = append(result, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *policyMapRepo) Delete(ctx context.Context, table, id string) error {
	if r.pool == nil {
		// (#156 R62) same honest-failure rule as Store.
		return fmt.Errorf("policy store unavailable: no database configured")
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table), id)
	return err
}

func (r *policyMapRepo) Get(ctx context.Context, table, id string) (map[string]any, error) {
	if r.pool == nil {
		return map[string]any{}, nil
	}
	if !isValidIdentifier(table) {
		return nil, fmt.Errorf("invalid table name")
	}
	var data []byte
	var created time.Time
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT data, created_at FROM %s WHERE id = $1`, table), id).Scan(&data, &created)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("unmarshal data: %w", err)
	}
	m["id"] = id
	m["created_at"] = created
	return m, nil
}
