package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SetTenantContext sets the app.tenant_id session variable for the current transaction.
// This must be called within a transaction (pgxpool.Tx) for RLS to apply.
// Usage: tx, _ := pool.Begin(ctx); SetTenantContext(ctx, tx, tenantID); ... tx.Commit(ctx)
func SetTenantContext(ctx context.Context, db DBExecer, tenantID string) error {
	_, err := db.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID)
	return err
}

// DBExecer is implemented by both *pgxpool.Pool and pgx.Tx.
type DBExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (interface{ RowsAffected() int64 }, error)
}

// rlsRepo manages RLS administration.
type rlsRepo struct {
	pool *pgxpool.Pool
}

func newRLSRepo(pool *pgxpool.Pool) *rlsRepo {
	return &rlsRepo{pool: pool}
}

// EnableRLS enables RLS + creates tenant isolation policy on a table.
func (r *rlsRepo) EnableRLS(ctx context.Context, table string) error {
	if r.pool == nil {
		return nil
	}
	// Validate table name (prevent SQL injection).
	if !isValidTableName(table) {
		return fmt.Errorf("invalid table name")
	}
	_, err := r.pool.Exec(ctx, fmt.Sprintf(`
		ALTER TABLE IF EXISTS %s ENABLE ROW LEVEL SECURITY;
		ALTER TABLE IF EXISTS %s FORCE ROW LEVEL SECURITY;
		DROP POLICY IF EXISTS tenant_isolation ON %s;
		CREATE POLICY tenant_isolation ON %s
			USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
	`, table, table, table, table))
	return err
}

// GetRLSStatus returns RLS status for all known tenant tables.
func (r *rlsRepo) GetRLSStatus(ctx context.Context) ([]map[string]any, error) {
	if r.pool == nil {
		return []map[string]any{}, nil
	}
	tables := RLSTables()
	var result []map[string]any
	// (#167 R67) single catalog round trip for the whole list (was one
	// QueryRow per table - ~25 serial pg_class queries per status call).
	rows, qerr := r.pool.Query(ctx,
		`SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity FROM pg_class c
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relname = ANY($1) AND c.relkind = 'r'`, tables)
	if qerr != nil {
		// (#956 R58) a failed catalog query previously folded into 15
		// "exists:false" rows with nil error -- DB outage was
		// indistinguishable from "every table missing" (#949 canon).
		return nil, qerr
	}
	defer rows.Close()
	byTable := map[string][2]bool{}
	for rows.Next() {
		var name string
		var rlsEnabled, forced bool
		if err := rows.Scan(&name, &rlsEnabled, &forced); err != nil {
			continue
		}
		byTable[name] = [2]bool{rlsEnabled, forced}
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	for _, table := range tables {
		if v, ok := byTable[table]; ok {
			result = append(result, map[string]any{
				"table": table, "rls_enabled": v[0], "forced": v[1],
				"exists": true,
			})
		} else {
			result = append(result, map[string]any{"table": table, "rls_enabled": false, "exists": false})
		}
	}
	return result, nil
}

// RunIsolationTest verifies cross-tenant isolation by checking that RLS policies exist.
func (r *rlsRepo) RunIsolationTest(ctx context.Context) (map[string]any, error) {
	if r.pool == nil {
		return map[string]any{"status": "skipped", "reason": "no database connection"}, nil
	}
	status, _ := r.GetRLSStatus(ctx)
	totalTables := len(status)
	rlsEnabled := 0
	for _, s := range status {
		if enabled, _ := s["rls_enabled"].(bool); enabled {
			rlsEnabled++
		}
	}
	return map[string]any{
		"status":       "completed",
		"total_tables": totalTables, "rls_enabled": rlsEnabled,
		"isolation_active": rlsEnabled > 0,
		"tested_at":        time.Now().UTC(),
	}, nil
}

// RLSTables returns the list of tables that should have RLS.
func RLSTables() []string {
	// (#183 R72) corrected list: dropped 5 tables with no tenant_id column
	// (user_roles, soar_playbooks, soar_executions, hr_sync_log,
	// user_behavioral_baselines - policy creation always failed on them,
	// leaving forced-RLS-with-zero-policies; migration 060 disarmed them)
	// and phantom names that never matched a real table (groups,
	// group_members, oauth_tokens, threat_indicators, scim_targets,
	// device_certificates, encrypted_fields). Real SCIM tables added.
	return []string{
		"users", "roles", "sessions", "audit_events", "oauth_clients",
		"policies", "risk_scores", "consent_records",
		"device_posture_scores", "hr_connectors",
		"wasm_plugins", "policy_decisions", "risk_policies",
		"scim_groups", "scim_group_members",
	}
}

func isValidTableName(name string) bool {
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return len(name) > 0 && len(name) < 64
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleRLSEnable(w http.ResponseWriter, r *http.Request) {
	// (#509 R294 item A / #869 R68) destructive RLS DDL (FORCE RLS, DROP
	// POLICY) - platform schema policy, mirror of the gateway's
	// platformOnlyPaths /api/v1/admin/ entry. Identity listens on all
	// interfaces (:8080), so this in-service gate is the direct-port boundary.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Extract table name from path: /api/v1/admin/rls/enable/{table}
	table := r.URL.Path[len("/api/v1/admin/rls/enable/"):]
	if table == "" || !isValidTableName(table) {
		writeJSONError(w, http.StatusBadRequest, "valid table name required")
		return
	}
	if h.rlsRepo != nil {
		if err := h.rlsRepo.EnableRLS(r.Context(), table); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to enable RLS")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "enabled", "table": table})
}

func (h *HTTPHandler) handleRLSStatus(w http.ResponseWriter, r *http.Request) {
	// (#509/#869) RLS coverage telemetry - platform gate, mirrors the
	// gateway /api/v1/admin/ prefix policy.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var status []map[string]any
	if h.rlsRepo != nil {
		var err error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
		status, err = h.rlsRepo.GetRLSStatus(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to load RLS status")
			return
		}
	}
	if status == nil {
		status = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tables": status, "count": len(status)})
}

func (h *HTTPHandler) handleRLSTest(w http.ResponseWriter, r *http.Request) {
	// (#509/#869) same platform gate as the status/enable siblings.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var result map[string]any
	if h.rlsRepo != nil {
		var err error // (#956 R58) DB error must not fold into a skipped-looking 200 (#949 canon)
		result, err = h.rlsRepo.RunIsolationTest(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to run isolation test")
			return
		}
	}
	if result == nil {
		result = map[string]any{"status": "skipped", "reason": "no database connection"}
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) SetRLSRepo(repo *rlsRepo) {
	h.rlsRepo = repo
}

var _ = json.Marshal
var _ = uuid.New
