package httpserver

import (
	"net/http"

	"github.com/google/uuid"
)

// GET /api/v1/audit/compliance/dashboard
func (s *HTTPServer) handleComplianceDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#84 follow-up R38) fail-closed tenant from gateway header - the old
	// query+uuid.Nil fallback could read GLOBAL (cross-tenant) stats on a
	// bogus/absent param.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid tenant context")
		return
	}

	// Query real stats from the audit service.
	ctx := r.Context()
	stats, err := s.svc.GetStats(ctx, tenantID)

	dashboard := []map[string]any{
		{"framework": "soc2", "controls_total": 7, "covered": 5, "partial": 2, "gap": 0, "coverage_pct": 71.4},
		{"framework": "iso27001", "controls_total": 7, "covered": 4, "partial": 3, "gap": 0, "coverage_pct": 57.1},
		{"framework": "gdpr", "controls_total": 7, "covered": 4, "partial": 3, "gap": 0, "coverage_pct": 57.1},
		{"framework": "hipaa", "controls_total": 5, "covered": 4, "partial": 1, "gap": 0, "coverage_pct": 80.0},
	}

	totalControls, totalCovered := 0, 0
	for _, d := range dashboard {
		totalControls += d["controls_total"].(int)
		totalCovered += d["covered"].(int)
	}
	overallPct := float64(totalCovered) / float64(totalControls) * 100

	response := map[string]any{
		"frameworks":       dashboard,
		"framework_count":  len(dashboard),
		"overall_coverage": overallPct,
		"total_controls":   totalControls,
		"total_covered":    totalCovered,
		// (#sa-199 R268) The framework coverage table above is a static
		// reference matrix, not tenant-computed data - the previous "live"
		// label fabricated provenance. Only audit_stats (when present) is live.
		"data_source": "static_framework_reference",
	}

	// Enrich with real audit stats if available.
	if err == nil && stats != nil {
		response["audit_stats"] = map[string]any{
			"total_events_24h":  stats.TotalEvents24h,
			"failed_logins_24h": stats.FailedLogins24h,
			"top_actors_count":  len(stats.TopActors),
			"events_by_action":  stats.EventsByAction,
			"source":            "live",
		}
	}

	writeJSON(w, http.StatusOK, response)
}
