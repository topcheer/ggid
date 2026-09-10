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

		// Total users (non-deleted)
		if statErr == nil {
			statErr = pool.QueryRow(ctx, `
				SELECT count(*) FROM users WHERE deleted_at IS NULL AND ($1::uuid IS NULL OR tenant_id = $1)
			`, tenantID).Scan(&stats.TotalUsers)
		}

		// Active sessions (non-revoked, created in last 24h)
		if statErr == nil {
			statErr = pool.QueryRow(ctx, `
				SELECT count(*) FROM sessions WHERE revoked_at IS NULL AND created_at > NOW() - INTERVAL '24 hours'
				AND ($1::uuid IS NULL OR tenant_id = $1)
			`, tenantID).Scan(&stats.ActiveSessions)
		}

		// OAuth clients count
		if statErr == nil {
			statErr = pool.QueryRow(ctx, `
				SELECT count(*) FROM oauth_clients WHERE enabled = true
				AND ($1::uuid IS NULL OR tenant_id = $1)
			`, tenantID).Scan(&stats.OAuthClients)
		}

		// Login stats from audit_events.
		// Failed logins: action='user.login', result='failure'.
		// Successful logins: action='token_issued', result='success'
		// (OAuth password grant logs token_issued, not user.login success).
		since := time.Now().Add(-24 * time.Hour)
		if statErr == nil {
			statErr = pool.QueryRow(ctx, `
				SELECT count(*) FILTER (WHERE action = 'user.login' AND result = 'failure') AS failed,
				       count(*) FILTER (WHERE action = 'token_issued' AND result = 'success') AS success
				FROM audit_events WHERE action IN ('user.login', 'token_issued') AND created_at > $1
				AND ($2::uuid IS NULL OR tenant_id = $2)
			`, since, tenantID).Scan(&stats.FailedLogins24h, &stats.SuccessfulLogins24h)
		}

		// Audit events from last 24h
		if statErr == nil {
			statErr = pool.QueryRow(ctx, `
				SELECT count(*) FROM audit_events WHERE created_at > $1
				AND ($2::uuid IS NULL OR tenant_id = $2)
			`, since, tenantID).Scan(&stats.AuditEvents24h)
		}

		// MFA enrollment rate from mfa_devices table
		if statErr == nil && stats.TotalUsers > 0 {
			var mfaCount int
			if err := pool.QueryRow(ctx, `
					SELECT count(DISTINCT user_id) FROM mfa_devices WHERE verified_at IS NOT NULL
					AND ($1::uuid IS NULL OR tenant_id = $1)
				`, tenantID).Scan(&mfaCount); err != nil {
				statErr = err
			} else if mfaCount > 0 {
				stats.MFAEnrollmentRate = (mfaCount * 100) / stats.TotalUsers
			}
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
