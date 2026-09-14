package httpserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// nullIfEmpty returns nil for an empty string so SQL `($N IS NULL OR ...)`
// optional filters work.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// POST /api/v1/audit/retention/execute — manually trigger retention policy execution.
// Reads all enabled retention policies, executes cleanup based on retention_days + action.
func (s *HTTPServer) handleRetentionExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#665 R56) executing retention deletes audit events - platform admin
	// only, per the #635 canon.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// Header is authoritative; query param must match when present.
	// Otherwise a caller could trigger another tenant's policy deletes.
	headerTenant := r.Header.Get("X-Tenant-ID")
	tenantIDStr := r.URL.Query().Get("tenant_id")
	if headerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if tenantIDStr == "" || tenantIDStr != headerTenant {
		tenantIDStr = headerTenant
	}

	// Get all retention policies from PG
	var policies []*RetentionPolicy
	if s.memMapRepo2 != nil {
		rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_retention_policies", tenantIDStr, 1000)
		if err != nil {
			// (#621 R42) error was dropped: DB fault fabricated an empty 200
			// retention policies list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load retention policies")
			return
		}
		for _, row := range rows {
			p := &RetentionPolicy{
				ID: amGetString(row, "id"), TenantID: amGetString(row, "tenant_id"),
				EventType: amGetString(row, "event_type"), Action: amGetString(row, "action"),
				Enabled: amGetBool(row, "enabled"),
			}
			if !p.Enabled {
				continue
			}
			// P1: Skip policies with empty tenant_id (they would affect all tenants)
			if p.TenantID == "" {
				continue
			}
			if tenantIDStr != "" && p.TenantID != tenantIDStr {
				continue
			}
			policies = append(policies, p)
		}
	}

	if len(policies) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":            "no_policies",
			"deleted_count":     0,
			"anonymized_count":  0,
			"policies_executed": 0,
		})
		return
	}

	// Execute each policy
	now := time.Now().UTC()
	executedPolicies := []map[string]any{}
	totalDeleted := 0
	totalAnonymized := 0

	for _, p := range policies {
		if p.TenantID == "" {
			// Fail-closed (R150): a policy without a tenant would delete or
			// anonymize EVERY tenant's events. Skip and surface it.
			slog.Warn("retention execute: skipping policy without tenant_id", "policy_id", p.ID)
			executedPolicies = append(executedPolicies, map[string]any{
				"policy_id": p.ID, "event_type": p.EventType,
				"action": p.Action, "error": "policy has no tenant_id",
			})
			continue
		}
		if p.RetentionDays <= 0 {
			continue // unlimited
		}

		cutoff := now.AddDate(0, 0, -p.RetentionDays)

		// (#66 R32) All retention mutations now run through runBatched:
		// bounded ctid batches, each in its own short transaction with a
		// lock_timeout - a large cutoff window previously produced ONE
		// unbounded DELETE/UPDATE holding row locks across millions of rows
		// on the hottest table with no timeout guard anywhere in the stack.
		// The SET LOCAL mutation-unlock stays per-batch (pgx extended
		// protocol rejects multi-statement Exec - R149 lesson).
		if p.Action == "delete" || p.Action == "anonymize" {
			if p.TenantID == "" {
				// Unreachable (skipped at load) but kept as a fail-closed
				// guard: an untenant-scoped purge must never run implicitly.
				continue
			}
			n, merr := s.runBatched(r.Context(), p, cutoff, p.Action == "anonymize")
			if merr != nil {
				slog.Error("retention execute: mutation failed", "policy_id", p.ID, "action", p.Action, "error", merr)
				executedPolicies = append(executedPolicies, map[string]any{
					"policy_id": p.ID, "event_type": p.EventType,
					"action": p.Action, "error": "execution failed",
				})
				continue
			}
			if p.Action == "anonymize" {
				totalAnonymized += n
			} else {
				totalDeleted += n
			}
		}

		executedPolicies = append(executedPolicies, map[string]any{
			"policy_id":      p.ID,
			"event_type":     p.EventType,
			"retention_days": p.RetentionDays,
			"action":         p.Action,
			"cutoff_date":    cutoff.Format(time.RFC3339),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "executed",
		"deleted_count":     totalDeleted,
		"anonymized_count":  totalAnonymized,
		"policies_executed": len(executedPolicies),
		"policy_details":    executedPolicies,
		"executed_at":       now.Format(time.RFC3339),
	})
}

// retentionBatchSize bounds each retention mutation transaction (#66 R32).
const retentionBatchSize = 10000

// runBatched applies the policy's delete/anonymize mutation in bounded ctid
// batches, each batch in its own short transaction carrying a lock_timeout.
// Returns the total number of affected rows across all batches.
func (s *HTTPServer) runBatched(ctx context.Context, p *RetentionPolicy, cutoff time.Time, anonymize bool) (int, error) {
	mut := fmt.Sprintf(`DELETE FROM audit_events WHERE ctid IN (
			SELECT ctid FROM audit_events
			WHERE created_at < $1 AND tenant_id = $2 AND ($3::text IS NULL OR event_type = $3)
			LIMIT %d)`, retentionBatchSize)
	if anonymize {
		mut = fmt.Sprintf(`UPDATE audit_events SET actor_ip = NULL, user_agent = NULL, metadata = '{}'::jsonb WHERE ctid IN (
			SELECT ctid FROM audit_events
			WHERE created_at < $1 AND tenant_id = $2 AND ($3::text IS NULL OR event_type = $3)
			LIMIT %d)`, retentionBatchSize)
	}

	total := 0
	for {
		n, done, err := s.execRetentionBatch(ctx, mut, p, cutoff)
		total += n
		if err != nil {
			return total, err
		}
		if done {
			return total, nil
		}
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
	}
}

// execRetentionBatch runs one bounded mutation batch in its own transaction.
func (s *HTTPServer) execRetentionBatch(ctx context.Context, mut string, p *RetentionPolicy, cutoff time.Time) (int, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)

	// Two separate Execs: pgx extended protocol rejects multi-statement Exec.
	if _, err = tx.Exec(ctx, `SET LOCAL app.allow_audit_mutation = 'on'`); err != nil {
		return 0, false, err
	}
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return 0, false, err
	}
	tag, err := tx.Exec(ctx, mut, cutoff, p.TenantID, nullIfEmpty(p.EventType))
	if err != nil {
		return 0, false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	n := int(tag.RowsAffected())
	return n, n < retentionBatchSize, nil
}
