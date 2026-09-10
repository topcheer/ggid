package server

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// GET /api/v1/identity/dashboard/stats
// Returns aggregate statistics for the dashboard widget.
func (h *HTTPHandler) handleDashboardStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ctx := r.Context()

	type dashboardStats struct {
		TotalUsers            int `json:"total_users"`
		ActiveSessions        int `json:"active_sessions"`
		FailedLogins24h       int `json:"failed_logins_24h"`
		SuccessfulLogins24h   int `json:"successful_logins_24h"`
		MFAEnrollmentRate     int `json:"mfa_enrollment_rate"`
		AuditEvents24h        int `json:"audit_events_24h"`
		PendingAccessRequests int `json:"pending_access_requests"`
		OAuthClients          int `json:"oauth_clients"`
	}

	stats := dashboardStats{}

	// Real DB queries when pool is available
	if pool := h.svc.Pool(); pool != nil {
		tenantID := tenantIDFromContext(ctx)

		// SECURITY (R26 P2): removed X-Tenant-ID header fallback —
		// it allowed tenant spoofing. Require authenticated tenant
		// context only; fail-closed when absent.
		if tenantID == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant context required"})
			return
		}

		// (#465 R259) the set_config Exec was ineffective by construction
		// (is_local=true on pool.Exec = own implicit tx; the GUC reverted
		// before the queries ran) and its error was discarded - removed.
		// The ($1::uuid IS NULL OR tenant_id = $1) param filters in every
		// stat query do the actual tenant scoping.

		// (#150-family R63) every Scan error used to be discarded, so a DB
		// degradation served zero-valued stats with 200 - a security
		// dashboard showing "0 failed logins" is the most dangerous
		// fabricated value. Chain the first error and fail honestly.
		var statErr error

		// (#479 R269) these were SIX serial QueryRow round-trips (summed
		// latency, two of them full audit_events scans). Independent
		// metrics, same tenant filter - collapsed into ONE round-trip via
		// scalar subqueries; the three audit metrics share a single
		// audit_events scan (top-level WHERE + FILTER). Error semantics
		// preserved: one Scan, first error fails honestly (R63/R259).
		since := time.Now().Add(-24 * time.Hour)
		var mfaCount int
		statErr = pool.QueryRow(ctx, `
			SELECT
				(SELECT count(*) FROM users WHERE deleted_at IS NULL
					AND ($1::uuid IS NULL OR tenant_id = $1)),
				(SELECT count(*) FROM sessions WHERE revoked_at IS NULL
					AND created_at > NOW() - INTERVAL '24 hours'
					AND ($1::uuid IS NULL OR tenant_id = $1)),
				(SELECT count(*) FROM oauth_clients WHERE enabled = true
					AND ($1::uuid IS NULL OR tenant_id = $1)),
				count(*) FILTER (WHERE action = 'user.login' AND result = 'failure'),
				count(*) FILTER (WHERE action = 'token_issued' AND result = 'success'),
				count(*),
				(SELECT count(DISTINCT user_id) FROM mfa_devices WHERE verified_at IS NOT NULL
					AND ($1::uuid IS NULL OR tenant_id = $1))
			FROM audit_events
			WHERE created_at > $2 AND ($1::uuid IS NULL OR tenant_id = $1)
		`, tenantID, since).Scan(
			&stats.TotalUsers, &stats.ActiveSessions, &stats.OAuthClients,
			&stats.FailedLogins24h, &stats.SuccessfulLogins24h, &stats.AuditEvents24h,
			&mfaCount)
		if statErr == nil && stats.TotalUsers > 0 && mfaCount > 0 {
			stats.MFAEnrollmentRate = (mfaCount * 100) / stats.TotalUsers
		}

		if statErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "dashboard stats unavailable")
			return
		}
	}

	writeJSON(w, http.StatusOK, stats)
}

// tenantIDFromContext extracts tenant ID from context, returns nil if absent.
func tenantIDFromContext(ctx context.Context) *uuid.UUID {
	v := ctx.Value("tenant_id")
	if v == nil {
		return nil
	}
	id, ok := v.(uuid.UUID)
	if !ok {
		return nil
	}
	return &id
}
