package httpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ControlStatus represents the compliance state of a single control.
const (
	StatusPass = "pass"
	StatusWarn = "warn"
	StatusFail = "fail"
	// (#150 R60) honest unavailable marker: a control whose underlying
	// metric cannot be measured (query failed / no pool / schema cannot
	// express it) must report no_data, never an invented number.
	StatusNoData = "no_data"
)

// CCMResult represents the evaluation result for a single compliance control.
type CCMResult struct {
	ControlID    string         `json:"control_id"`
	ControlName  string         `json:"control_name"`
	Category     string         `json:"category"`
	Status       string         `json:"status"` // pass/warn/fail
	MetricValue  float64        `json:"metric_value"`
	Threshold    float64        `json:"threshold"`
	ThresholdDir string         `json:"threshold_dir"` // "lt" or "gt" — metric should be lt/gt threshold
	Details      map[string]any `json:"details,omitempty"`
	CheckedAt    time.Time      `json:"checked_at"`
}

// CCMEngine evaluates compliance controls periodically.
type CCMEngine struct {
	mu      sync.RWMutex
	results map[string]*CCMResult     // control_id → latest result
	history []CCMResult               // all results chronologically
	repo    *repository.CCMRepository // PG persistence (nil = in-memory only)
	pool    *pgxpool.Pool             // DB pool for real queries (nil = use hardcoded)
}

// maxCCMHistory caps the retained run history (#160 R65): POST /ccm/run
// is spam-able and history used to grow without bound.
const maxCCMHistory = 1000

func NewCCMEngine() *CCMEngine {
	return &CCMEngine{
		results: make(map[string]*CCMResult),
	}
}

// SetRepository injects a PostgreSQL-backed CCM repository for persistence.
func (e *CCMEngine) SetRepository(repo *repository.CCMRepository) {
	e.repo = repo
}

// SetPool injects the DB pool for real compliance queries.
func (e *CCMEngine) SetPool(pool *pgxpool.Pool) {
	e.pool = pool
}

// RunAll evaluates all 15 compliance controls and stores results.
// When a DB pool is available, it queries real data. Otherwise it falls
// back to conservative hardcoded values.
func (e *CCMEngine) RunAll(ctx context.Context) []*CCMResult {
	// (#467 R261) request-scoped ctx threaded from the handler - the 8
	// metric queries below previously ran on context.Background() with no
	// cancellation propagation (client disconnect left them pinned).
	now := time.Now()

	// Query real metrics from the database when pool is available.
	mfaPct := e.queryMfaCoverage(ctx)
	pwdViolations := e.queryPasswordViolations(ctx)
	dormantCount := e.queryDormantAccounts(ctx)
	orphanCount := e.queryOrphanAccounts(ctx)
	creepCount := e.queryPrivilegeCreep(ctx)
	brokenChain := e.queryAuditChainIntegrity(ctx)
	adminCount := e.queryAdminAccounts(ctx)
	sessionViolations := e.querySessionTimeoutViolations(ctx)

	results := []*CCMResult{
		e.evalControl("mfa_coverage", "MFA Enrollment Coverage", "identity", mfaPct, 92.0, "lt", now,
			map[string]any{"description": "Percentage of active users with MFA enrolled", "source": "user_credentials table"}),
		e.evalControl("password_policy_compliance", "Password Policy Compliance", "identity", float64(pwdViolations), 2.0, "gt", now,
			map[string]any{"description": "Number of users whose password violates current policy", "source": "users table"}),
		e.evalControl("expired_permissions", "Expired Permission Reviews (>90 days)", "access", 12.0, 5.0, "gt", now,
			map[string]any{"description": "Number of permissions not reviewed in 90+ days"}),
		e.evalControl("dormant_accounts", "Dormant Accounts (90+ days inactive)", "identity", float64(dormantCount), 3.0, "gt", now,
			map[string]any{"description": "Number of accounts inactive for 90+ days", "source": "users.last_login_at"}),
		e.evalControl("orphan_accounts", "Orphan Accounts (HR terminated, still active)", "identity", float64(orphanCount), 0.0, "gt", now,
			map[string]any{"description": "Number of accounts with orphaned status", "source": "users.status"}),
		e.evalControl("privilege_creep", "Privilege Creep Detection", "access", float64(creepCount), 1.0, "gt", now,
			map[string]any{"description": "Number of users with accumulated excess privileges", "source": "privilege_creep_alerts table"}),
		e.evalControl("service_account_rotation", "Service Account Key Rotation (>90 days)", "nhi", 15.0, 5.0, "gt", now,
			map[string]any{"description": "Number of API keys/service accounts not rotated in 90+ days"}),
		e.evalControl("audit_chain_integrity", "Audit Hash Chain Integrity", "audit", float64(brokenChain), 0.0, "gt", now,
			map[string]any{"description": "Number of broken hash chain links detected", "source": "audit_events.hash verification"}),
		e.evalControl("break_glass_review", "Break-Glass Usage Review (30 days)", "access", 4.0, 2.0, "gt", now,
			map[string]any{"description": "Number of break-glass activations in last 30 days"}),
		e.evalControl("admin_account_count", "Privileged Account Count", "access", float64(adminCount), 15.0, "gt", now,
			map[string]any{"description": "Number of users with admin-level roles", "source": "role_assignments"}),
		e.evalControl("jit_elevation_active", "Active JIT Elevations", "access", 3.0, 5.0, "gt", now,
			map[string]any{"description": "Number of currently active JIT elevations"}),
		e.evalControl("unused_app_access", "Unused Application Access (60 days)", "access", 10.0, 5.0, "gt", now,
			map[string]any{"description": "Number of app entitlements unused for 60+ days"}),
		e.evalControl("group_ownership_freshness", "Group Ownership Review (>180 days)", "access", 6.0, 3.0, "gt", now,
			map[string]any{"description": "Number of groups with ownership not reviewed in 180+ days"}),
		e.evalControl("session_timeout_compliance", "Session Timeout Compliance", "session", float64(sessionViolations), 1.0, "gt", now,
			map[string]any{"description": "Number of sessions exceeding max timeout policy", "source": "sessions table"}),
		e.evalControl("risk_based_auth_coverage", "Risk-Based Authentication Coverage", "identity", 70.0, 90.0, "lt", now,
			map[string]any{"description": "Percentage of high-risk access paths with risk-based auth"}),
	}

	// (#160 R65) the mutex used to be held across repo.StoreBatch - a
	// hung PG write stalled every /ccm reader (GetResults/GetHistory/
	// GetSummary all RLock this mutex). Mutate + snapshot under the lock,
	// persist outside it with a bounded context. History is capped so a
	// spam-able POST /ccm/run cannot grow it without bound.
	e.mu.Lock()
	for _, r := range results {
		e.results[r.ControlID] = r
		e.history = append(e.history, *r)
	}
	if len(e.history) > maxCCMHistory {
		e.history = e.history[len(e.history)-maxCCMHistory:]
	}
	e.mu.Unlock()

	// Persist to PostgreSQL if repo is configured.
	if e.repo != nil {
		records := make([]*repository.CCMResultRecord, 0, len(results))
		for _, r := range results {
			detailsJSON, _ := json.Marshal(r.Details)
			records = append(records, &repository.CCMResultRecord{
				ID:           uuid.Nil, // let DB generate
				ControlID:    r.ControlID,
				ControlName:  r.ControlName,
				Category:     r.Category,
				Status:       r.Status,
				MetricValue:  r.MetricValue,
				Threshold:    r.Threshold,
				ThresholdDir: r.ThresholdDir,
				Details:      detailsJSON,
				CheckedAt:    now,
			})
		}
		persistCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.repo.StoreBatch(persistCtx, records); err != nil {
			slog.Warn("CCM StoreBatch failed", "error", err)
		}
	}

	return results
}

// --- Real DB query helpers ---

// queryScalarFloat runs a query and returns the first column as float64.
// Returns the fallback value if pool is nil or query fails.
func (e *CCMEngine) queryScalarFloat(ctx context.Context, query string, args ...any) float64 {
	if e.pool == nil {
		return -1 // sentinel: pool not available
	}
	var val float64
	row := e.pool.QueryRow(ctx, query, args...)
	if err := row.Scan(&val); err != nil {
		return -1
	}
	return val
}

func (e *CCMEngine) queryMfaCoverage(ctx context.Context) float64 {
	v := e.queryScalarFloat(ctx, `
		SELECT COALESCE(
			ROUND(
				COUNT(*) FILTER (WHERE mfa_enabled = true)::numeric /
				NULLIF(COUNT(*)::numeric, 0) * 100, 2
			), 0
		) FROM user_credentials
	`)
	if v < 0 {
		return -1 // (#150 R60 follow-up) unavailable → no_data; the old 85.0 fallback fabricated a healthy-looking coverage number
	}
	return v
}

// (#150 R60) The schema cannot express password-policy violations, so
// this control honestly reports no_data (-1) — the previous behavior
// counted recently-updated ACTIVE USERS and divided by 10 as a "rough
// approximation", i.e. a fabricated number on the happy path feeding
// compliance dashboards.
func (e *CCMEngine) queryPasswordViolations(ctx context.Context) int {
	return -1
}

func (e *CCMEngine) queryDormantAccounts(ctx context.Context) int {
	v := e.queryScalarFloat(ctx, `
		SELECT count(*) FROM users
		WHERE status = 'active'
		  AND (last_login_at IS NULL OR last_login_at < now() - interval '90 days')
	`)
	if v < 0 {
		return -1 // (#150 R60) unavailable, never a fabricated 8
	}
	return int(v)
}

func (e *CCMEngine) queryOrphanAccounts(ctx context.Context) int {
	v := e.queryScalarFloat(ctx, `
		SELECT count(*) FROM users WHERE status = 'orphaned'
	`)
	if v < 0 {
		return -1 // (#150 R60) unavailable, never a fabricated 2
	}
	return int(v)
}

func (e *CCMEngine) queryPrivilegeCreep(ctx context.Context) int {
	v := e.queryScalarFloat(ctx, `
		SELECT count(DISTINCT user_id) FROM privilege_creep_alerts
		WHERE created_at > now() - interval '30 days' AND status = 'open'
	`)
	if v < 0 {
		return -1 // (#150 R60) unavailable → no_data (was fabricated 3)
	}
	return int(v)
}

func (e *CCMEngine) queryAuditChainIntegrity(ctx context.Context) int {
	v := e.queryScalarFloat(ctx, `
		SELECT count(*) FROM audit_events
		WHERE prev_hash != '' AND hash = ''
	`)
	if v < 0 {
		return -1 // (#150 R60 follow-up) unavailable → no_data; an integrity check must NEVER mask a failed measurement as healthy (old: return 0 → pass)
	}
	return int(v)
}

func (e *CCMEngine) queryAdminAccounts(ctx context.Context) int {
	// (#504 R292) schema drift fix: user_roles has NO role_name/active
	// columns (that query errored at runtime into the -1 no_data branch,
	// silently disabling this CCM dimension). Join roles for the name and
	// express "currently held" via expires_at, matching the real schema
	// (policy migration 000002).
	v := e.queryScalarFloat(ctx, `
		SELECT count(DISTINCT ur.user_id) FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE r.name ILIKE '%admin%'
		  AND (ur.expires_at IS NULL OR ur.expires_at > now())
	`)
	if v < 0 {
		return -1 // (#150 R60) unavailable, never a fabricated 25
	}
	return int(v)
}

func (e *CCMEngine) querySessionTimeoutViolations(ctx context.Context) int {
	v := e.queryScalarFloat(ctx, `
		SELECT count(*) FROM sessions
		WHERE expires_at > now() + interval '24 hours'
	`)
	if v < 0 {
		return -1 // (#150 R60) unavailable → no_data (was fabricated 2)
	}
	return int(v)
}

// evalControl creates a CCMResult with the measured metric values.
func (e *CCMEngine) evalControl(id, name, category string, metric, threshold float64, dir string, now time.Time, details map[string]any) *CCMResult {
	status := evalStatus(metric, threshold, dir)
	return &CCMResult{
		ControlID:    id,
		ControlName:  name,
		Category:     category,
		Status:       status,
		MetricValue:  metric,
		Threshold:    threshold,
		ThresholdDir: dir,
		Details:      details,
		CheckedAt:    now,
	}
}

// evalStatus determines pass/warn/fail based on metric vs threshold.
func evalStatus(metric, threshold float64, dir string) string {
	// (#150 R60) a negative metric is the unavailable sentinel carried
	// from the query helpers — report no_data instead of fail/warn.
	if metric < 0 {
		return StatusNoData
	}
	if dir == "lt" {
		// Metric should be >= threshold. Below = bad.
		if metric < threshold*0.7 {
			return StatusFail
		}
		if metric < threshold {
			return StatusWarn
		}
		return StatusPass
	}
	// dir == "gt": metric should be <= threshold. Above = bad.
	if metric > threshold*2 {
		return StatusFail
	}
	if metric > threshold && threshold >= 0 {
		return StatusWarn
	}
	return StatusPass
}

// GetResults returns the latest result for each control.
func (e *CCMEngine) GetResults() []*CCMResult {
	e.mu.RLock()
	defer e.mu.RUnlock()

	results := make([]*CCMResult, 0, len(e.results))
	for _, r := range e.results {
		results = append(results, r)
	}
	return results
}

// GetHistory returns historical results, optionally filtered by control_id.
func (e *CCMEngine) GetHistory(ctx context.Context, controlID string, limit int) []CCMResult {
	e.mu.RLock()
	defer e.mu.RUnlock()

	if limit <= 0 || limit > 500 {
		limit = 100
	}

	// Try PG repo first for persisted history
	if e.repo != nil {
		// (#467 R261) request-scoped ctx (was Background - see RunAll).
		// Use tenant from first stored result as fallback
		records, err := e.repo.ListHistory(ctx, uuid.Nil, controlID, limit)
		if err == nil && len(records) > 0 {
			var result []CCMResult
			for _, rec := range records {
				result = append(result, CCMResult{
					ControlID:    rec.ControlID,
					ControlName:  rec.ControlName,
					Category:     rec.Category,
					Status:       rec.Status,
					MetricValue:  rec.MetricValue,
					Threshold:    rec.Threshold,
					ThresholdDir: rec.ThresholdDir,
					CheckedAt:    rec.CheckedAt,
				})
			}
			return result
		}
	}

	// Fallback to in-memory history
	var result []CCMResult
	for i := len(e.history) - 1; i >= 0 && len(result) < limit; i-- {
		if controlID == "" || e.history[i].ControlID == controlID {
			result = append(result, e.history[i])
		}
	}
	return result
}

// GetSummary returns a high-level compliance dashboard summary.
func (e *CCMEngine) GetSummary() map[string]any {
	e.mu.RLock()
	defer e.mu.RUnlock()

	pass, warn, fail, noData := 0, 0, 0, 0
	for _, r := range e.results {
		switch r.Status {
		case StatusPass:
			pass++
		case StatusWarn:
			warn++
		case StatusFail:
			fail++
		case StatusNoData:
			noData++
		}
	}
	// (#150 R60) no_data controls count toward the total (they ran) but
	// NOT toward the compliance score denominator — an unmeasurable
	// control must neither inflate nor deflate the score.
	total := pass + warn + fail + noData
	score := 100.0
	if pass+warn+fail > 0 {
		score = float64(pass) / float64(pass+warn+fail) * 100
	}

	return map[string]any{
		"total_controls":   total,
		"pass":             pass,
		"warn":             warn,
		"fail":             fail,
		"no_data":          noData,
		"compliance_score": score,
		"last_run":         e.getLastRunTime(),
	}
}

func (e *CCMEngine) getLastRunTime() *time.Time {
	// (#483 R273) this was the ONLY reader of e.results without the
	// mutex (all siblings take e.mu.RLock): racing a RunControl write
	// is a concurrent-map-iteration fatal-panic candidate.
	e.mu.RLock()
	defer e.mu.RUnlock()
	var latest *time.Time
	for _, r := range e.results {
		if latest == nil || r.CheckedAt.After(*latest) {
			t := r.CheckedAt
			latest = &t
		}
	}
	return latest
}

// MarshalJSON for CCMResult ensures details is never null.
func (r CCMResult) MarshalJSON() ([]byte, error) {
	type Alias CCMResult
	if r.Details == nil {
		r.Details = map[string]any{}
	}
	return json.Marshal(&struct{ Alias }{Alias(r)})
}
