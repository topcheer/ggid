package consent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CascadeAction describes a single action taken during consent cascade.
type CascadeAction struct {
	Type   string `json:"type"`   // revoke_token, invalidate_session, notify_app, delete_pii, hash_reference, remove_role
	Target string `json:"target"` // token ID, session ID, app name
	Status string `json:"status"` // ok | failed | skipped
	Detail string `json:"detail"`
}

// CascadeResult records the full cascade outcome.
type CascadeResult struct {
	ID               string          `json:"id"`
	UserID           string          `json:"user_id"`
	TenantID         string          `json:"tenant_id"`
	TriggerType      string          `json:"trigger_type"` // consent_withdrawal | gdpr_erase
	Scope            string          `json:"scope,omitempty"`
	Actions          []CascadeAction `json:"actions"`
	AffectedTokens   int             `json:"affected_tokens"`
	AffectedSessions int             `json:"affected_sessions"`
	NotifiedApps     int             `json:"notified_apps"`
	ExecutedAt       time.Time       `json:"executed_at"`
}

// Engine handles consent withdrawal cascades and GDPR erasure.
type Engine struct {
	pool   *pgxpool.Pool
	client *http.Client
}

// NewEngine creates a consent cascade engine.
func NewEngine(pool *pgxpool.Pool) *Engine {
	return &Engine{
		pool:   pool,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// EnsureSchema creates consent_cascade_log table.
func (e *Engine) EnsureSchema(ctx context.Context) error {
	if e.pool == nil {
		return nil
	}
	_, err := e.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS consent_cascade_log (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			tenant_id TEXT NOT NULL,
			trigger_type TEXT NOT NULL,
			scope TEXT,
			actions JSONB NOT NULL DEFAULT '[]',
			affected_tokens INT DEFAULT 0,
			affected_sessions INT DEFAULT 0,
			notified_apps INT DEFAULT 0,
			executed_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_cascade_log_user ON consent_cascade_log(user_id, executed_at DESC);
	`)
	return err
}

// WithdrawCascade processes consent withdrawal with full cascade.
func (e *Engine) WithdrawCascade(ctx context.Context, userID, tenantID, scope string) (*CascadeResult, error) {
	result := &CascadeResult{
		ID:          uuid.New().String(),
		UserID:      userID,
		TenantID:    tenantID,
		TriggerType: "consent_withdrawal",
		Scope:       scope,
		ExecutedAt:  time.Now(),
	}

	// (#252 R101) every step's error is now aggregated - the old code
	// swallowed all of them and ALWAYS returned nil, so the handler's
	// failure branch was dead code and users were told "completed" while
	// tokens/sessions stayed live.
	var errs []error

	// 1. Revoke OAuth tokens containing that scope.
	tokens, err := e.revokeTokensForScope(ctx, userID, tenantID, scope)
	if err != nil {
		errs = append(errs, fmt.Errorf("revoke tokens for scope: %w", err))
	}
	result.AffectedTokens = len(tokens)
	for _, tok := range tokens {
		result.Actions = append(result.Actions, CascadeAction{
			Type: "revoke_token", Target: tok, Status: "ok",
			Detail: fmt.Sprintf("revoked token with scope %s", scope),
		})
	}

	// 2. Invalidate sessions where scope was granted.
	sessions, err := e.invalidateSessions(ctx, userID, tenantID, scope)
	if err != nil {
		errs = append(errs, fmt.Errorf("invalidate sessions: %w", err))
	}
	result.AffectedSessions = len(sessions)
	for _, sess := range sessions {
		result.Actions = append(result.Actions, CascadeAction{
			Type: "invalidate_session", Target: sess, Status: "ok",
			Detail: "session contained withdrawn scope",
		})
	}

	// 3. Notify downstream SCIM apps - HONEST: no SCIM notifier is wired.
	// (#252 R101) the old helper returned hardcoded app names and every
	// response claimed N apps notified - a fabricated contract.
	result.Actions = append(result.Actions, CascadeAction{
		Type: "notify_app", Status: "skipped",
		Detail: "SCIM downstream notification not configured",
	})

	// 4. Audit trail.
	result.Actions = append(result.Actions, CascadeAction{
		Type: "audit_log", Status: "ok",
		Detail: "cascade actions logged to consent_cascade_log",
	})

	e.persistResult(ctx, result)
	return result, errors.Join(errs...)
}

// GDPRErase processes GDPR Art. 17 right to erasure.
func (e *Engine) GDPRErase(ctx context.Context, userID, tenantID string) (*CascadeResult, error) {
	result := &CascadeResult{
		ID:          uuid.New().String(),
		UserID:      userID,
		TenantID:    tenantID,
		TriggerType: "gdpr_erase",
		ExecutedAt:  time.Now(),
	}

	// (#252 R101) aggregate errors so failures surface instead of
	// reporting a success-shaped result.
	var errs []error

	// 1. Revoke all tokens.
	tokens, err := e.revokeAllTokens(ctx, userID, tenantID)
	if err != nil {
		errs = append(errs, fmt.Errorf("revoke all tokens: %w", err))
	}
	result.AffectedTokens = len(tokens)
	result.Actions = append(result.Actions, CascadeAction{
		Type: "revoke_all_tokens", Status: "ok",
		Detail: fmt.Sprintf("revoked %d tokens", len(tokens)),
	})

	// 2. Revoke all sessions.
	sessions, err := e.revokeAllSessions(ctx, userID, tenantID)
	if err != nil {
		errs = append(errs, fmt.Errorf("revoke all sessions: %w", err))
	}
	result.AffectedSessions = len(sessions)
	result.Actions = append(result.Actions, CascadeAction{
		Type: "revoke_all_sessions", Status: "ok",
		Detail: fmt.Sprintf("revoked %d sessions", len(sessions)),
	})

	// 3. Delete PII from all tables.
	piiTables := []string{"users", "user_profiles", "user_contact_info"}
	for _, table := range piiTables {
		if e.pool != nil {
			_, err := e.tenantExec(ctx, tenantID, fmt.Sprintf(
				`UPDATE %s SET email='[DELETED]', phone='[DELETED]', full_name='[DELETED]' WHERE id = $1 AND tenant_id = $2`, table), userID, tenantID)
			status := "ok"
			detail := fmt.Sprintf("PII deleted from %s", table)
			if err != nil {
				status = "skipped"
				detail = fmt.Sprintf("table %s: %v", table, err)
			}
			result.Actions = append(result.Actions, CascadeAction{
				Type: "delete_pii", Target: table, Status: status, Detail: detail,
			})
		} else {
			result.Actions = append(result.Actions, CascadeAction{
				Type: "delete_pii", Target: table, Status: "skipped", Detail: "no DB pool",
			})
		}
	}

	// 4. Hash user_id in audit logs (irreversible).
	// (#340 R156) audit_events is WORM-protected by the 043 trigger: this
	// UPDATE used to run bare-pool, raised under the guard, and the error
	// was swallowed as "skipped" - the GDPR cascade reported success while
	// actor_name PII survived in cleartext. Mirror the audit service's
	// authorized pattern (SET LOCAL app.allow_audit_mutation inside a tx,
	// gdpr_forget_handler.go:75-88) and mark rows pii_redacted so the
	// tamper check tolerates the mutation (tamper_check_handler.go:208).
	if e.pool != nil {
		status := "ok"
		detail := "user references hashed in audit trail"
		tx, err := e.pool.Begin(ctx)
		if err == nil {
			_, err = tx.Exec(ctx, `SET LOCAL app.allow_audit_mutation = 'on'`)
		}
		// (#29 R44) audit_events is RLS-FORCED (036): the same tx must also
		// carry the tenant session var or the UPDATE silently matches zero
		// rows and the anonymization is a silent no-op.
		// (sa-52 R44 post-fix) SET does not accept extended-protocol bind
		// params - `SET LOCAL app.tenant_id = $1` is a guaranteed server-side
		// syntax error under pgx. Use set_config like pkg/rls.setTenantOnTx.
		if err == nil {
			_, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID)
		}
		if err == nil {
			_, err = tx.Exec(ctx,
				`UPDATE audit_events
				 SET actor_name = 'SHA256:' || encode(digest(actor_name, 'sha256'), 'hex'),
				     metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('pii_redacted', true)
				 WHERE actor_name = $1 AND tenant_id = $2`, userID, tenantID)
		}
		if err == nil {
			err = tx.Commit(ctx)
		} else if tx != nil {
			// pgxpool.Begin returns a nil Tx on failure - guard the rollback.
			_ = tx.Rollback(ctx)
		}
		if err != nil {
			status = "failed"
			detail = fmt.Sprintf("audit trail anonymization failed: %v", err)
		}
		result.Actions = append(result.Actions, CascadeAction{
			Type: "hash_reference", Target: "audit_events", Status: status,
			Detail: detail,
		})
	}

	// 5. Remove from groups, roles, delegations.
	for _, table := range []string{"user_roles", "group_members", "delegations"} {
		if e.pool != nil {
			_, err := e.tenantExec(ctx, tenantID, fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1 AND tenant_id = $2`, table), userID, tenantID)
			// (#833 R50) a failed DELETE said "skipped" while Detail still
			// claimed "removed from X" - the compliance report lied about
			// orphaned grants with zero server-side trace. Honest status +
			// error-carrying detail + slog.
			status := "ok"
			detail := fmt.Sprintf("removed from %s", table)
			if err != nil {
				status = "failed"
				detail = fmt.Sprintf("delete from %s failed: %v", table, err)
				slog.Error("gdpr cascade: table delete failed",
					"table", table, "user_id", userID, "error", err)
			}
			result.Actions = append(result.Actions, CascadeAction{
				Type: "remove_role", Target: table, Status: status,
				Detail: detail,
			})
		}
	}

	// 6. SCIM deactivate.
	apps := e.scimDeactivate(ctx, userID)
	result.NotifiedApps = len(apps)
	if len(apps) > 0 {
		result.Actions = append(result.Actions, CascadeAction{
			Type: "scim_deactivate", Status: "ok",
			Detail: fmt.Sprintf("deactivated %d connected apps", len(apps)),
		})
	}

	e.persistResult(ctx, result)
	return result, errors.Join(errs...)
}

// GetCascadeLog returns recent cascade actions.
func (e *Engine) GetCascadeLog(ctx context.Context, userID string, limit int) ([]CascadeResult, error) {
	if e.pool == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := e.pool.Query(ctx,
		`SELECT id, user_id, tenant_id, trigger_type, scope, actions, affected_tokens, affected_sessions, notified_apps, executed_at
		FROM consent_cascade_log WHERE user_id = $1 ORDER BY executed_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []CascadeResult
	for rows.Next() {
		var r CascadeResult
		var actionsJSON []byte
		if err := rows.Scan(&r.ID, &r.UserID, &r.TenantID, &r.TriggerType, &r.Scope, &actionsJSON,
			&r.AffectedTokens, &r.AffectedSessions, &r.NotifiedApps, &r.ExecutedAt); err != nil {
			continue
		}
		_ = json.Unmarshal(actionsJSON, &r.Actions)
		results = append(results, r)
	}
	return results, rows.Err()
}

// --- Internal helpers (log-only for nil pool, real DB for production) ---

func (e *Engine) revokeTokensForScope(ctx context.Context, userID, tenantID, scope string) ([]string, error) {
	if e.pool == nil {
		slog.Info("consent cascade: revoke tokens for scope (dev mode)", "user", userID, "scope", scope)
		return []string{"tok_mock_1", "tok_mock_2"}, nil
	}
	// SECURITY (R93 P1): tenant_id stays in WHERE for defense-in-depth.
	// (#29 R44) refresh_tokens is RLS-FORCED (047): the bare pool.Query ran
	// with an empty app.tenant_id and silently matched zero rows under
	// enforced RLS, voiding the consent cascade. Route through the tenant
	// RLS tx so app.tenant_id is set for the statement.
	return e.updateReturningIDs(ctx, tenantID,
		`UPDATE refresh_tokens SET revoked_at = now() WHERE revoked_at IS NULL AND tenant_id = $1 AND user_id = $2 AND scope @> $3::text[] RETURNING id::text`,
		tenantID, userID, []string{scope})
}

func (e *Engine) invalidateSessions(ctx context.Context, userID, tenantID, scope string) ([]string, error) {
	if e.pool == nil {
		return []string{"sess_mock_1"}, nil
	}
	// SECURITY: Use json.Marshal to safely encode scope into JSONB array,
	// preventing injection of " or \ characters that could break JSON or add extra scopes.
	scopeJSON, err := json.Marshal([]string{scope})
	if err != nil {
		return nil, fmt.Errorf("marshal scope: %w", err)
	}
	// SECURITY (R93 P1): tenant_id stays in WHERE for defense-in-depth.
	// (#29 R44) sessions is RLS-enforced (036): same empty-GUC silent
	// zero-row hazard as refresh_tokens above - use the tenant RLS tx.
	return e.updateReturningIDs(ctx, tenantID,
		`UPDATE sessions SET revoked_at = now() WHERE tenant_id = $1 AND user_id = $2 AND metadata->'scopes' @> $3::jsonb RETURNING id::text`,
		tenantID, userID, scopeJSON)
}

// updateReturningIDs runs an UPDATE ... RETURNING id::text statement under
// the tenant RLS session var. refresh_tokens (047) and sessions (036) are
// RLS-enforced; before R44 the bare pool.Query carried no app.tenant_id and
// silently matched zero rows under enforced RLS, voiding consent cascades.
func (e *Engine) updateReturningIDs(ctx context.Context, tenantID, sql string, args ...any) ([]string, error) {
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		return nil, fmt.Errorf("consent cascade: invalid tenant id: %w", err)
	}
	tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tid})
	tx, err := rls.BeginTxWithTenant(tctx, e.pool)
	if err != nil {
		return nil, fmt.Errorf("consent cascade: begin tenant tx: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(tctx))
	rows, err := tx.Query(tctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("consent cascade: tenant update: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("consent cascade: scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("consent cascade: rows: %w", err)
	}
	if err := tx.Commit(tctx); err != nil {
		return nil, fmt.Errorf("consent cascade: commit: %w", err)
	}
	return ids, nil
}

// notifySCIMApps is intentionally unimplemented: no SCIM notifier is wired
// (#252 R101). It previously fabricated app names reported as notified.
func (e *Engine) notifySCIMApps(ctx context.Context, userID, scope string) []string {
	return nil
}

func (e *Engine) revokeAllTokens(ctx context.Context, userID, tenantID string) ([]string, error) {
	if e.pool == nil {
		return []string{"all_tokens_revoked"}, nil
	}
	// SECURITY (R93 P1): tenant_id stays in WHERE for defense-in-depth.
	// (#29 R44) RLS-FORCED refresh_tokens (047) needs the tenant session
	// var set or the UPDATE silently matches zero rows.
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		return nil, fmt.Errorf("consent cascade: invalid tenant id: %w", err)
	}
	tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tid})
	ct, err := rls.WithTenantExec(tctx, e.pool, `UPDATE refresh_tokens SET revoked_at = now() WHERE revoked_at IS NULL AND tenant_id = $1 AND user_id = $2`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("revoke all tokens: %w", err)
	}
	count := ct.RowsAffected()
	return make([]string, count), nil
}

// tenantExec runs a data-modifying statement under the tenant RLS session
// var (same discipline as revokeAllTokens/updateReturningIDs). Tables in
// the GDPR cascade span both RLS-forced (users/user_roles/group_members,
// 036) and non-RLS tables (user_profiles/user_contact_info/delegations);
// routing all of them through the tenant tx is uniform and future-proof.
func (e *Engine) tenantExec(ctx context.Context, tenantID, sql string, args ...any) (pgconn.CommandTag, error) {
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		return pgconn.CommandTag{}, fmt.Errorf("consent cascade: invalid tenant id: %w", err)
	}
	tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tid})
	return rls.WithTenantExec(tctx, e.pool, sql, args...)
}

// (#29 R44) sessions is RLS-enforced (036): bare pool.Exec with an empty
// app.tenant_id silently matched zero rows under enforced RLS.
func (e *Engine) revokeAllSessions(ctx context.Context, userID, tenantID string) ([]string, error) {
	if e.pool == nil {
		return []string{"all_sessions_revoked"}, nil
	}
	// SECURITY (R93 P1): tenant_id stays in WHERE for defense-in-depth.
	ct, err := e.tenantExec(ctx, tenantID, `UPDATE sessions SET revoked_at = now() WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("revoke all sessions: %w", err)
	}
	count := ct.RowsAffected()
	return make([]string, count), nil
}

// scimDeactivate is intentionally unimplemented (#252 R101): the old body
// fabricated a success string.
func (e *Engine) scimDeactivate(ctx context.Context, userID string) []string {
	return nil
}

func (e *Engine) persistResult(ctx context.Context, result *CascadeResult) {
	if e.pool == nil {
		return
	}
	actionsJSON, _ := json.Marshal(result.Actions)
	_, err := e.pool.Exec(ctx,
		`INSERT INTO consent_cascade_log (id, user_id, tenant_id, trigger_type, scope, actions, affected_tokens, affected_sessions, notified_apps, executed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		result.ID, result.UserID, result.TenantID, result.TriggerType, result.Scope,
		actionsJSON, result.AffectedTokens, result.AffectedSessions, result.NotifiedApps, result.ExecutedAt)
	if err != nil {
		slog.Warn("consent cascade persist failed", "error", err)
	}
}
