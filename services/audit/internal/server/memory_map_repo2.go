package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// auditMemoryMapRepo2 provides PG persistence for the remaining audit stores.
// Covers: evidence_integrity, webhook_deliveries, dsr_requests, collect_schedules, event_dedup
// Also provides generic JSONB helpers reused by auth.
type auditMemoryMapRepo2 struct {
	pool *pgxpool.Pool
}

func NewAuditMemoryMapRepo2(pool *pgxpool.Pool) *auditMemoryMapRepo2 {
	return &auditMemoryMapRepo2{pool: pool}
}

func (r *auditMemoryMapRepo2) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS evidence_integrity (
			id TEXT PRIMARY KEY, evidence_id TEXT NOT NULL, hash TEXT,
			algorithm TEXT DEFAULT 'sha256', verified BOOLEAN DEFAULT FALSE,
			verified_by TEXT, created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS webhook_deliveries (
			id TEXT PRIMARY KEY, tenant_id UUID, webhook_id TEXT, event_type TEXT,
			payload JSONB DEFAULT '{}', status TEXT DEFAULT 'pending',
			response_code INT, attempts INT DEFAULT 0, error TEXT,
			created_at TIMESTAMPTZ DEFAULT now()
		);
		-- (#846 R56) converged on the 018_data_governance shape: migration
		-- 024's id-TEXT block is IF NOT EXISTS and lands after 018 in the
		-- numeric order, so the main deployment track table is UUID-shaped.
		CREATE TABLE IF NOT EXISTS dsr_requests (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL, user_id UUID NOT NULL,
			request_type TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
			details JSONB DEFAULT '{}',
			handled_by UUID, handled_at TIMESTAMPTZ, result_data JSONB,
			completed_at TIMESTAMPTZ, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_dsr_tenant ON dsr_requests(tenant_id, status, created_at DESC);
		CREATE TABLE IF NOT EXISTS collect_schedules (
			id TEXT PRIMARY KEY, tenant_id UUID, name TEXT, source TEXT,
			interval_minutes INT DEFAULT 60, enabled BOOLEAN DEFAULT TRUE,
			last_run TIMESTAMPTZ, config JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS event_dedup (
			id TEXT PRIMARY KEY, event_hash TEXT UNIQUE,
			first_seen TIMESTAMPTZ DEFAULT now(), last_seen TIMESTAMPTZ DEFAULT now(), seen_count INT DEFAULT 1
		);
		CREATE TABLE IF NOT EXISTS audit_incidents (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		-- (#116 R49) incident list filters on data->>'tenant_id' and sorts on
		-- created_at; without these expression indexes every list request was
		-- a full seq scan + sort of the whole table.
		CREATE INDEX IF NOT EXISTS idx_audit_incidents_tenant_created
			ON audit_incidents ((data->>'tenant_id'), created_at DESC);
		CREATE TABLE IF NOT EXISTS audit_event_subscriptions (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS audit_reports (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS audit_sig_records (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		-- Task-C: dashboard widgets via generic JSONB helpers. The legacy typed
		-- schema lacked the "data" column, silently breaking persistence.
		CREATE TABLE IF NOT EXISTS dashboard_widgets (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		ALTER TABLE dashboard_widgets ADD COLUMN IF NOT EXISTS data JSONB DEFAULT '{}';
		ALTER TABLE dashboard_widgets ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ DEFAULT now();
		-- Task-C: alert/anomaly detection rules (/api/v1/audit/rules).
		CREATE TABLE IF NOT EXISTS audit_anomaly_rules (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		-- Task-C: alert evaluation config singleton (/api/v1/audit/alert-evaluation/config).
		CREATE TABLE IF NOT EXISTS audit_alert_eval_config (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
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

// --- Generic JSONB helpers (also used by auth repo) ---

func (r *auditMemoryMapRepo2) StoreJSON(ctx context.Context, table, id string, data map[string]any) error {
	if r.pool == nil {
		return nil
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
	}
	jsonData, _ := json.Marshal(data)
	_, err := r.pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s (id, data, created_at) VALUES ($1, $2, now())
		 ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, table), id, jsonData)
	return err
}

// ListJSONTenant (#166 R67) pushes the tenant predicate and the LIMIT into
// SQL: ListJSON pulled EVERY tenant's rows (no WHERE, no LIMIT) and callers
// filtered in Go - full-table wire transfer + N unmarshals per request.
// Rows with an empty/absent data tenant_id are legacy/system rows and stay
// visible, matching the old app-side filter behavior.
func (r *auditMemoryMapRepo2) ListJSONTenant(ctx context.Context, table, tenantID string, limit int) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	if !isValidIdentifier(table) || limit <= 0 {
		return nil, fmt.Errorf("invalid arguments")
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, data, created_at FROM %s
		 WHERE COALESCE(data->>'tenant_id', '') IN ('', $1)
		 ORDER BY created_at DESC LIMIT $2`, table), tenantID, limit)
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
			// (#880 R73) pool leg: surface, don't truncate.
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

func (r *auditMemoryMapRepo2) DeleteJSON(ctx context.Context, table, id string) error {
	if r.pool == nil {
		return nil
	}
	if !isValidIdentifier(table) {
		return fmt.Errorf("invalid table name")
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table), id)
	return err
}

// ListJSONByColumn (#459 R251) pushes a data-column predicate + LIMIT into
// SQL: the previous pattern pulled every row then matched the column in Go.
// ListJSONLimit (#459 R252) bounds cross-tenant list reads: plain ListJSON
// has no WHERE and no LIMIT, so rule-set tables transfer the full history on
// every evaluation pass.
func (r *auditMemoryMapRepo2) ListJSONLimit(ctx context.Context, table string, limit int) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	if !isValidIdentifier(table) || limit <= 0 {
		return nil, fmt.Errorf("invalid arguments")
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, data, created_at FROM %s ORDER BY created_at DESC LIMIT $1`, table), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id string
		var data []byte
		var createdAt time.Time
		if err := rows.Scan(&id, &data, &createdAt); err != nil {
			continue
		}
		m := map[string]any{}
		_ = json.Unmarshal(data, &m)
		m["id"] = id
		m["created_at"] = createdAt
		result = append(result, m)
	}
	return result, rows.Err()
}

func (r *auditMemoryMapRepo2) ListJSONByColumn(ctx context.Context, table, col, val string, limit int) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	if !isValidIdentifier(table) || !isValidIdentifier(col) || limit <= 0 {
		return nil, fmt.Errorf("invalid arguments")
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, data, created_at FROM %s WHERE data->>%s = $1 ORDER BY created_at DESC LIMIT $2`, table, col), val, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id string
		var data []byte
		var createdAt time.Time
		if err := rows.Scan(&id, &data, &createdAt); err != nil {
			continue
		}
		m := map[string]any{}
		_ = json.Unmarshal(data, &m)
		m["id"] = id
		m["created_at"] = createdAt
		result = append(result, m)
	}
	return result, rows.Err()
}

func (r *auditMemoryMapRepo2) GetJSON(ctx context.Context, table, id string) (map[string]any, error) {
	if r.pool == nil {
		return nil, fmt.Errorf("not found")
	}
	if !isValidIdentifier(table) {
		return nil, fmt.Errorf("invalid table name")
	}
	var data []byte
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT data FROM %s WHERE id = $1`, table), id).Scan(&data)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	json.Unmarshal(data, &m)
	return m, nil
}

// --- Typed helpers: Webhook Delivery ---

func (r *auditMemoryMapRepo2) StoreWebhookDelivery(ctx context.Context, d map[string]any) error {
	if r.pool == nil {
		return nil
	}
	id, _ := d["id"].(string)
	if id == "" {
		id = uuid.New().String()
		d["id"] = id
	}
	return r.StoreJSON(ctx, "webhook_deliveries", id, d)
}

// (#459 R250) ListWebhookDeliveries removed: zero callers since the
// webhook-deliveries handler moved to ListJSONTenant (bounded); the plain
// ListJSON here was an unbounded full scan waiting to regress if ever
// called. Store/DeleteWebhookDelivery stay keyed and bounded for the
// #53 webhook wiring.

func (r *auditMemoryMapRepo2) DeleteWebhookDelivery(ctx context.Context, id string) error {
	return r.DeleteJSON(ctx, "webhook_deliveries", id)
}

// --- Typed helpers: DSR Request ---

func (r *auditMemoryMapRepo2) StoreDSR(ctx context.Context, d map[string]any) error {
	if r.pool == nil {
		return nil
	}
	id, _ := d["id"].(string)
	if id == "" {
		id = uuid.New().String()
		d["id"] = id
	}
	return r.StoreJSON(ctx, "dsr_requests", id, d)
}

// (#459 R251) ListDSRs removed: zero callers (dead unbounded helper).

// --- Typed helpers: Integrity Record ---

func (r *auditMemoryMapRepo2) StoreIntegrity(ctx context.Context, evidenceID, hash string, verified bool, verifiedBy string) error {
	if r.pool == nil {
		return nil
	}
	id := uuid.New().String()
	_, err := r.pool.Exec(ctx, `INSERT INTO evidence_integrity (id, evidence_id, hash, verified, verified_by) VALUES ($1,$2,$3,$4,$5)`,
		id, evidenceID, hash, verified, verifiedBy)
	return err
}

func (r *auditMemoryMapRepo2) ListIntegrityByEvidence(ctx context.Context, evidenceID string) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id, evidence_id, hash, algorithm, verified, verified_by, created_at FROM evidence_integrity WHERE evidence_id=$1 ORDER BY created_at DESC`, evidenceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		m := map[string]any{}
		var id, evID, hash, algo, vb string
		var verified bool
		var created time.Time
		if err := rows.Scan(&id, &evID, &hash, &algo, &verified, &vb, &created); err != nil {
			// (#880 R73) surface, don't drop integrity rows.
			return nil, err
		}
		m["id"] = id
		m["evidence_id"] = evID
		m["hash"] = hash
		m["algorithm"] = algo
		m["verified"] = verified
		m["verified_by"] = vb
		m["created_at"] = created
		result = append(result, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// --- Typed helpers: Collect Schedule ---

func (r *auditMemoryMapRepo2) StoreSchedule(ctx context.Context, d map[string]any) error {
	id, _ := d["id"].(string)
	if id == "" {
		id = uuid.New().String()
		d["id"] = id
	}
	return r.StoreJSON(ctx, "collect_schedules", id, d)
}

// (#459 R251) ListSchedules removed: zero callers (the identity-side
// Scheduler.ListSchedules is a different type).

// --- Typed helpers: Event Dedup ---

func (r *auditMemoryMapRepo2) CheckAndStoreDedup(ctx context.Context, eventHash string) (bool, error) {
	if r.pool == nil {
		return false, nil
	}
	id := uuid.New().String()
	_, err := r.pool.Exec(ctx, `INSERT INTO event_dedup (id, event_hash) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, eventHash)
	if err == nil {
		return true, nil // new event
	}
	return false, nil // duplicate
}
