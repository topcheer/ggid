package httpserver

import (
	"fmt"

	"github.com/google/uuid"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// containsAdminScope checks if X-Scopes header contains platform:admin or tenant:admin.
func containsAdminScope(scopes string) bool {
	for _, s := range strings.Split(scopes, ",") {
		s = strings.TrimSpace(s)
		if s == "platform:admin" || s == "tenant:admin" {
			return true
		}
	}
	return false
}

// handleGlobalAuditDashboard provides a cross-tenant audit view for super admins.
// GET /api/v1/admin/audit/global
// Query params: limit, offset, action, severity
func (s *HTTPServer) handleGlobalAuditDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#682 R63) containsAdminScope accepted tenant:admin on this platform-
	// only cross-tenant surface and the query had NO tenant predicate - any
	// tenant:admin read all tenants' events (sa-19 F1). Mirror the
	// tamper_check canon: platform:admin sees global, tenant:admin is
	// filtered to the gateway-verified caller tenant, everyone else 403.
	scopes := r.Header.Get("X-Scopes")
	isPlatform := platformAdminScope(scopes)
	var callerTenant string
	if !isPlatform {
		if !containsAdminScope(scopes) {
			writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
			return
		}
		ts := r.Header.Get("X-Tenant-ID")
		if _, err := uuid.Parse(ts); err != nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required for tenant:admin")
			return
		}
		callerTenant = ts
	}

	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := parseIntSafe(l); err == nil && v > 0 && v <= 500 {
			limit = v
		}
	}
	offset := clampDashboardOffset(r.URL.Query().Get("offset"))
	// (#968 R62) keyset cursor: deep OFFSET pages re-scan the scanned range
	// on the partitioned audit table; `before` (RFC3339 created_at of the
	// last row of the previous page) lets the planner seek straight into the
	// (created_at DESC) index instead of skipping rows.
	before := time.Time{}
	if v := r.URL.Query().Get("before"); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			before = t
		}
	}

	actionFilter := r.URL.Query().Get("action")
	severityFilter := r.URL.Query().Get("severity")

	// Query audit events across all tenants from DB.
	// (sa-129 residual) pool==nil previously fell through to a calm
	// zero-event 200 - same masking class as the fixed err==nil gate.
	events := make([]map[string]any, 0)
	if s.pool == nil {
		writeJSONError(w, http.StatusInternalServerError, "database not configured")
		return
	}
	{
		query := `SELECT id, tenant_id, actor_type, actor_id, action, result, resource_type, resource_id,
			detail, created_at
			FROM audit_events WHERE 1=1`
		args := []any{}
		argIdx := 1
		if !isPlatform {
			// (#682 R63) tenant:admin sees only the verified caller tenant.
			query += ` AND tenant_id = $` + intToStr(argIdx)
			args = append(args, callerTenant)
			argIdx++
		}
		if actionFilter != "" {
			query += ` AND action = $` + intToStr(argIdx)
			args = append(args, actionFilter)
			argIdx++
		}
		if severityFilter != "" {
			query += ` AND (detail->>'severity') = $` + intToStr(argIdx)
			args = append(args, severityFilter)
			argIdx++
		}
		if !before.IsZero() {
			// (#968 R62) keyset page: created_at < cursor replaces OFFSET.
			query += ` AND created_at < $` + intToStr(argIdx)
			args = append(args, before)
			argIdx++
		}
		query += ` ORDER BY created_at DESC LIMIT $` + intToStr(argIdx)
		args = append(args, limit)
		argIdx++
		if before.IsZero() {
			query += ` OFFSET $` + intToStr(argIdx)
			args = append(args, offset)
		}

		rows, err := s.pool.Query(r.Context(), query, args...)
		if err != nil {
			// (#132 R54) the whole query was gated on if err == nil - a DB
			// outage fell through to a calm zero-event 200 on the global
			// audit dashboard (the surface meant to detect the outage).
			writeJSONError(w, http.StatusInternalServerError, "failed to load audit events")
			return
		}
		{
			defer rows.Close()
			for rows.Next() {
				var (
					id, tenantID, actorType, actorID, action, result, resourceType, resourceID, detail string
					createdAt                                                                          time.Time
				)
				if err := rows.Scan(&id, &tenantID, &actorType, &actorID, &action, &result, &resourceType, &resourceID, &detail, &createdAt); err != nil {
					continue
				}
				events = append(events, map[string]any{
					"id":            id,
					"tenant_id":     tenantID,
					"actor_type":    actorType,
					"actor_id":      actorID,
					"action":        action,
					"result":        result,
					"resource_type": resourceType,
					"resource_id":   resourceID,
					"detail":        detail,
					"created_at":    createdAt,
				})
			}
			if err := rows.Err(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to load audit events") // (#172 R69)
				return
			}
		}
	}

	// Summary statistics
	summary := map[string]any{
		"total_events":   len(events),
		"limit":          limit,
		"offset":         offset,
		"actions":        countByField(events, "action"),
		"results":        countByField(events, "result"),
		"tenants":        countByField(events, "tenant_id"),
		"resource_types": countByField(events, "resource_type"),
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"events":  events,
		"count":   len(events),
		"summary": summary,
	})
}

// handleGlobalThreatDashboard aggregates threat intelligence across tenants.
// GET /api/v1/admin/threats/dashboard
func (s *HTTPServer) handleGlobalThreatDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#682 R63) this surface had NO scope gate at all: per-tenant ITDR
	// posture keyed by tenant_id (tenant enumeration) + global incident
	// counts readable by any authenticated caller (sa-19 F2). Same mount
	// prefix as the gated global dashboard - omission, not design.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}

	now := time.Now().UTC()
	_24hAgo := now.Add(-24 * time.Hour)

	// Aggregate from ITDR detections
	itdrStats := map[string]any{
		"total_detections_24h": 0,
		"by_severity":          map[string]int{"critical": 0, "high": 0, "medium": 0, "low": 0},
		"by_status":            map[string]int{"open": 0, "investigating": 0, "resolved": 0},
	}

	if s.itdrRepo != nil {
		// Best-effort query — itdrRepo may have methods to count detections
		// We use the pool directly for a cross-tenant aggregation
		if s.pool != nil {
			// Count ITDR detections in the last 24h
			rows, err := s.pool.Query(r.Context(),
				`SELECT severity, status, COUNT(*) as cnt
				 FROM itdr_detections
				 WHERE detected_at >= $1
				 GROUP BY severity, status`,
				_24hAgo)
			if err == nil {
				defer rows.Close()
				for rows.Next() {
					var severity, status string
					var cnt int
					if err := rows.Scan(&severity, &status, &cnt); err != nil {
						continue
					}
					itdrStats["total_detections_24h"] = itdrStats["total_detections_24h"].(int) + cnt
					if sevMap, ok := itdrStats["by_severity"].(map[string]int); ok {
						sevMap[severity] += cnt
					}
					if statusMap, ok := itdrStats["by_status"].(map[string]int); ok {
						statusMap[status] += cnt
					}
				}
				if err := rows.Err(); err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to load ITDR detections") // (#172 R69)
					return
				}
			}
		}
	}

	// Threat intelligence indicators count
	threatIndicators := map[string]any{
		"total_indicators": 0,
		"active_feeds":     0,
	}
	if s.pool != nil {
		var totalIocs int
		// (#968 R62) was COUNT over threat_intel_indicators - a table that
		// does not exist (the collector writes threat_indicators,
		// threat_intel_repo.go). The query failed on a missing relation, the
		// error was swallowed, and the dashboard reported a permanent
		// fabricated zero while feeds ingested thousands of rows.
		err := s.pool.QueryRow(r.Context(),
			`SELECT COUNT(*) FROM threat_indicators WHERE expires_at IS NULL OR expires_at > $1`,
			now).Scan(&totalIocs)
		if err == nil {
			threatIndicators["total_indicators"] = totalIocs
		} else {
			slog.Warn("global dashboard: threat indicator count failed", "error", err)
		}
		var activeFeeds int
		err = s.pool.QueryRow(r.Context(),
			`SELECT COUNT(*) FROM threat_intel_sources WHERE enabled = true`).Scan(&activeFeeds)
		if err == nil {
			threatIndicators["active_feeds"] = activeFeeds
		} else {
			slog.Warn("global dashboard: active feed count failed", "error", err)
		}
	}

	// Active incidents count
	activeIncidents := 0
	if s.pool != nil {
		// (#502 R289) error was discarded - a failed count reported ZERO
		// open incidents on the global dashboard.
		// (#854 R59) audit_incidents has NO status column (shape =
		// id/data JSONB/created_at, memory_map_repo2.go:62-64 via
		// EnsureSchema) - the bare-column predicate 42703'd every request
		// (dashboard hard-down).
		if aerr := s.pool.QueryRow(r.Context(),
			`SELECT COUNT(*) FROM audit_incidents WHERE data->>'status' IN ('open', 'investigating')`).Scan(&activeIncidents); aerr != nil {
			slog.Warn("global dashboard: active-incident count failed", "error", aerr)
			writeJSONError(w, http.StatusInternalServerError, "failed to count active incidents")
			return
		}
	}

	// Per-tenant threat summary
	tenantThreats := make([]map[string]any, 0)
	if s.pool != nil {
		rows, err := s.pool.Query(r.Context(),
			`SELECT tenant_id, COUNT(*) FILTER (WHERE severity IN ('critical','high')) as critical_high,
			        COUNT(*) as total
			 FROM itdr_detections
			 WHERE detected_at >= $1
			 GROUP BY tenant_id
			 ORDER BY critical_high DESC
			 LIMIT 20`,
			_24hAgo)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var tenantID string
				var criticalHigh, total int
				if err := rows.Scan(&tenantID, &criticalHigh, &total); err != nil {
					continue
				}
				tenantThreats = append(tenantThreats, map[string]any{
					"tenant_id":     tenantID,
					"critical_high": criticalHigh,
					"total":         total,
				})
			}
			if err := rows.Err(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to load tenant threats") // (#172 R69)
				return
			}
		}
	}

	// Overall threat level
	threatLevel := "low"
	if critCount := itdrStats["by_severity"].(map[string]int)["critical"]; critCount > 10 {
		threatLevel = "critical"
	} else if critCount > 5 {
		threatLevel = "high"
	} else if highCount := itdrStats["by_severity"].(map[string]int)["high"]; highCount > 5 {
		threatLevel = "medium"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"threat_level":     threatLevel,
		"itdr_stats":       itdrStats,
		"threat_intel":     threatIndicators,
		"active_incidents": activeIncidents,
		"tenant_threats":   tenantThreats,
		"tenant_count":     len(tenantThreats),
		"window":           "24h",
		"generated_at":     now,
	})
}

// --- helpers ---

// maxDashboardOffset caps pagination OFFSET for the global audit dashboard.
// (#927 R48) offset had only a lower bound while limit was capped at 500:
// a platform:admin caller could pass MaxInt64 and force PG to scan and
// discard the whole cross-tenant audit_events table per request.
const maxDashboardOffset = 100000

// clampDashboardOffset parses the offset query param, defaulting to 0 for
// absent/negative/oversized values (mirrors the limit clamp style above).
func clampDashboardOffset(raw string) int {
	if raw == "" {
		return 0
	}
	if v, err := parseIntSafe(raw); err == nil && v >= 0 && v <= maxDashboardOffset {
		return v
	}
	return 0
}

func parseIntSafe(s string) (int, error) {
	var v int
	_, err := fmt.Sscanf(s, "%d", &v)
	return v, err
}

func intToStr(i int) string {
	return fmt.Sprintf("%d", i)
}

func countByField(events []map[string]any, field string) map[string]int {
	result := make(map[string]int)
	for _, e := range events {
		if val, ok := e[field].(string); ok && val != "" {
			result[val]++
		}
	}
	return result
}
