package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// oauthMapRepo provides PG persistence for OAuth in-memory stores.
// Covers: branding, client_scopes, dpop_bindings, resource_allow,
// custom_scopes, delegation_chains.
type oauthMapRepo struct {
	pool     *pgxpool.Pool
	fallback map[string]map[string]map[string]any // table → id → data (used when pool is nil)
	mu       sync.RWMutex
}

func newOAuthMapRepo(pool *pgxpool.Pool) *oauthMapRepo {
	return &oauthMapRepo{pool: pool, fallback: make(map[string]map[string]map[string]any)}
}

// errMapNotFound distinguishes a genuine MISS from an infrastructure
// failure in Get (#225 R89): the DPoP binding path must fail closed on
// infra errors but proceed normally on a miss, which the previous conflated
// fmt.Errorf("not found") made impossible to tell apart.
var errMapNotFound = errors.New("map repo: not found")

// mapRepoVar is the package-level instance set during buildHandler init.
// For tests without DB, init with nil pool (fallback map provides in-memory storage).
// oauthMapRepoAPI is the seam mapRepoVar is declared against (#225 R89):
// the DPoP binding path must be testable against a failing store, which a
// concrete *oauthMapRepo made impossible.
type oauthMapRepoAPI interface {
	EnsureSchema(ctx context.Context) error
	Store(ctx context.Context, table, id string, data map[string]any) error
	List(ctx context.Context, table string, limit int) ([]map[string]any, error)
	ListByKey(ctx context.Context, table, key, value string, limit int) ([]map[string]any, error)
	Get(ctx context.Context, table, id string) (map[string]any, error)
	Delete(ctx context.Context, table, id string) error
}

var mapRepoVar oauthMapRepoAPI = newOAuthMapRepo(nil)

func (r *oauthMapRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS oauth_branding (
			id TEXT PRIMARY KEY, client_id TEXT NOT NULL,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_oauth_branding_client ON oauth_branding(client_id);
		CREATE TABLE IF NOT EXISTS oauth_client_scopes (
			id TEXT PRIMARY KEY, client_id TEXT NOT NULL,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS oauth_dpop_bindings (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS oauth_resource_allow (
			id TEXT PRIMARY KEY, client_id TEXT NOT NULL,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS oauth_custom_scopes (
			id TEXT PRIMARY KEY, scope_name TEXT NOT NULL,
			data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS oauth_delegation_chains (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS oauth_client_lifecycles (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_agent_reviews (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_client_deprecations (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_consent_overrides (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_usage_policies (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_token_families (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_client_versions (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_par_store (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_consent_receipts (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_client_events (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_client_certs (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE IF NOT EXISTS oauth_consent_screens (id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now());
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

func (r *oauthMapRepo) Store(ctx context.Context, table, id string, data map[string]any) error {
	if r.pool == nil {
		if r.fallback == nil {
			return nil
		}
		if !isValidIdentifier(table) {
			return fmt.Errorf("invalid table name")
		}
		if id == "" {
			id = uuid.New().String()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.fallback[table] == nil {
			r.fallback[table] = make(map[string]map[string]any)
		}
		cp := make(map[string]any, len(data))
		for k, v := range data {
			cp[k] = v
		}
		r.fallback[table][id] = cp
		return nil
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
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

func (r *oauthMapRepo) List(ctx context.Context, table string, limit int) ([]map[string]any, error) {
	// (#721 R76 sa-45 P2-1) limit is mandatory: every caller must bound the
	// append-only table scan (drift/review jobs grow these tables without
	// bound). limit <= 0 falls back to the conservative default.
	if limit <= 0 {
		limit = 500
	}
	if r.pool == nil {
		if r.fallback == nil {
			return []map[string]any{}, nil
		}
		if !isValidIdentifier(table) {
			return nil, fmt.Errorf("invalid table name")
		}
		r.mu.RLock()
		defer r.mu.RUnlock()
		var result []map[string]any
		for _, data := range r.fallback[table] {
			cp := make(map[string]any, len(data))
			for k, v := range data {
				cp[k] = v
			}
			result = append(result, cp)
		}
		if result == nil {
			return []map[string]any{}, nil
		}
		if len(result) > limit {
			result = result[:limit]
		}
		return result, nil
	}
	if !isValidIdentifier(table) {
		return nil, fmt.Errorf("invalid table name")
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`SELECT id, data, created_at FROM %s ORDER BY created_at DESC LIMIT %d`, table, limit))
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
			// (#872 R70) silently skipping a row truncates the list.
			return nil, err
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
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

// ListByKey returns up to limit rows whose data->>key equals value, newest
// first. (#176 R70) pushes append-only-table filters into SQL instead of the
// unbounded full-table List + app-side linear scan.
func (r *oauthMapRepo) ListByKey(ctx context.Context, table, key, value string, limit int) ([]map[string]any, error) {
	if !isValidIdentifier(table) || !isValidIdentifier(key) {
		return nil, fmt.Errorf("invalid identifier")
	}
	if limit <= 0 {
		limit = 200
	}
	if r.pool == nil {
		if r.fallback == nil {
			return []map[string]any{}, nil
		}
		if !isValidIdentifier(table) {
			return nil, fmt.Errorf("invalid table name")
		}
		r.mu.RLock()
		defer r.mu.RUnlock()
		var result []map[string]any
		for _, data := range r.fallback[table] {
			if v, ok := data[key].(string); ok && v == value {
				cp := make(map[string]any, len(data))
				for k2, v2 := range data {
					cp[k2] = v2
				}
				result = append(result, cp)
			}
		}
		// newest first (RFC3339 UTC timestamps sort lexicographically), then cap
		sort.Slice(result, func(i, j int) bool {
			ti, _ := result[i]["timestamp"].(string)
			tj, _ := result[j]["timestamp"].(string)
			return ti > tj
		})
		if len(result) > limit {
			result = result[:limit]
		}
		if result == nil {
			return []map[string]any{}, nil
		}
		return result, nil
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, data, created_at FROM %s WHERE data->>'%s' = $1 ORDER BY created_at DESC LIMIT $2`, table, key), value, limit)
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
			// (#872 R70) same as List: a scan error must surface.
			return nil, err
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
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

func (r *oauthMapRepo) Get(ctx context.Context, table, id string) (map[string]any, error) {
	if r.pool == nil {
		if r.fallback == nil {
			return nil, errMapNotFound
		}
		if !isValidIdentifier(table) {
			return nil, fmt.Errorf("invalid table name")
		}
		r.mu.RLock()
		defer r.mu.RUnlock()
		if data, ok := r.fallback[table][id]; ok {
			cp := make(map[string]any, len(data))
			for k, v := range data {
				cp[k] = v
			}
			return cp, nil
		}
		return nil, errMapNotFound
	}
	if !isValidIdentifier(table) {
		return nil, fmt.Errorf("invalid table name")
	}
	var data []byte
	var created time.Time
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT data, created_at FROM %s WHERE id = $1`, table), id).Scan(&data, &created)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errMapNotFound
		}
		return nil, err
	}
	var m map[string]any
	json.Unmarshal(data, &m)
	m["id"] = id
	m["created_at"] = created
	return m, nil
}

func (r *oauthMapRepo) Delete(ctx context.Context, table, id string) error {
	if r.pool == nil {
		if r.fallback == nil {
			return nil
		}
		if !isValidIdentifier(table) {
			return fmt.Errorf("invalid table name")
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.fallback[table] != nil {
			delete(r.fallback[table], id)
		}
		return nil
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table), id)
	return err
}

// --- typed helpers ---

func (r *oauthMapRepo) StoreBranding(ctx context.Context, clientID string, data map[string]any) error {
	return r.Store(ctx, "oauth_branding", clientID, data)
}

func (r *oauthMapRepo) GetBranding(ctx context.Context, clientID string) (map[string]any, error) {
	return r.Get(ctx, "oauth_branding", clientID)
}

func (r *oauthMapRepo) StoreCustomScope(ctx context.Context, scopeName string, data map[string]any) error {
	return r.Store(ctx, "oauth_custom_scopes", scopeName, data)
}

func (r *oauthMapRepo) ListCustomScopes(ctx context.Context) ([]map[string]any, error) {
	return r.List(ctx, "oauth_custom_scopes", 500)
}
