package httpserver

import (
	"net/http"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

// GET /api/v1/security/dashboard
// Returns aggregate security metrics for the security center dashboard.
// Routed via gateway /api/v1/security prefix → audit service.
func (s *HTTPServer) handleSecurityDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Return structured response with typed empty arrays for frontend compatibility.
	// Security analytics data will be aggregated from auth events as the pipeline matures.
	resp := map[string]any{
		"total_active_sessions": 0,
		"failed_logins_24h":     0,
		"mfa_coverage_pct":      0,
		"blocked_ips":           0,
		"mfa_enrolled":          0,
		"mfa_not_enrolled":      0,
		"mfa_methods":           []map[string]any{},
		"session_locations":     []map[string]any{},
		"failed_login_chart":    []map[string]any{},
		"risky_ips":             []map[string]any{},
		"webauthn_devices":      []map[string]any{},
	}

	// Aggregate from audit events if service available
	if s.svc != nil {
		ctx := r.Context()
		since := time.Now().Add(-24 * time.Hour)
		// Extract tenant ID from request header
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		tenantID, _ := uuid.Parse(tenantIDStr)
		if tenantID == uuid.Nil {
			// No tenant context — return empty dashboard instead of hardcoded fallback.
			writeJSON(w, http.StatusOK, map[string]any{
				"failed_logins_24h": 0, "total_events_24h": 0,
				"error": "X-Tenant-ID header required",
			})
			return
		}
		// (#565 F5 R322) single aggregate query for the failure counts.
		// The old per-action ListEvents loop issued 2 queries per action
		// (~8 sequential per dashboard GET) AND double-counted overlapping
		// names via LIKE '%action%' ("login" also matched "user.login").
		totalFailed := 0
		if c, err := s.svc.CountEventsByActions(ctx, tenantID, []string{"login", "user.login", "token_issued"}, "failure", since); err == nil {
			totalFailed = c
		}
		// Also count total events for activity
		totalFilter := domain.ListFilter{TenantID: tenantID, StartTime: &since}
		if _, count, err := s.svc.ListEvents(ctx, totalFilter, 1, 1); err == nil {
			resp["total_events_24h"] = count
		}
		resp["failed_logins_24h"] = totalFailed
	}

	writeJSON(w, http.StatusOK, resp)
}
