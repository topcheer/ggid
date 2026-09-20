package httpserver

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"

	"github.com/google/uuid"
)

type complianceScheduleStore struct{}

var globalSchedules = &complianceSchedule{
	schedules: []map[string]any{},
}

type complianceSchedule struct {
	mu        sync.RWMutex
	schedules []map[string]any
}

// POST/GET/DELETE /api/v1/audit/compliance-schedules
// DB-backed: uses compliance_schedules table. Falls back to in-memory when pool is nil.
func (s *HTTPServer) handleComplianceScheduleCRUD(w http.ResponseWriter, r *http.Request) {
	// (#941 R52) SECURITY: admin gate. The twin routes /api/v1/audit/compliance[-/]schedules
	// sit behind the gateway "/api/v1/audit/" admin prefix, but the bare alias
	// /api/v1/compliance/schedules (http.go:367) escaped it - the only gate
	// was tenant context, so ANY authenticated tenant member could create
	// schedules with arbitrary recipients (an outbound-exfil channel once
	// report delivery is wired) and DELETE the tenant's compliance controls.
	// Mirror the #938 canon: compliance-schedule triage is tenant-admin data.
	if !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// (#766 R499) fail-closed tenant from the gateway-injected X-Tenant-ID
	// header (mirror aggregation_handler #84 R38): the table previously had
	// no tenant column at all - the list returned the GLOBAL table and
	// DELETE/GET by bare id hit any tenant's row (cross-tenant BOLA).
	tenantID := r.Header.Get("X-Tenant-ID")
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if _, err := uuid.Parse(tenantID); err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid tenant context")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if s.pool != nil {
			rows, err := s.pool.Query(r.Context(), `
				SELECT id::text, data::text, created_at FROM compliance_schedules
				WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
			if err != nil {
				// (#161 R65) a failed DB read used to silently fall through to
				// the in-memory list (permanently stale in PG mode - POST only
				// writes the DB) and serve it as 200. Fail honestly instead;
				// the memory list is only the no-pool boot mode's source.
				slog.Error("compliance schedule list failed", "error", err)
				writeJSONError(w, http.StatusServiceUnavailable, "schedule store unavailable")
				return
			}
			defer rows.Close()
			schedules := []map[string]any{}
			for rows.Next() {
				var id, dataStr string
				var createdAt interface{}
				if err := rows.Scan(&id, &dataStr, &createdAt); err != nil {
					// (#587 R29) #161 fixed whole-query failure; row-level
					// swallow still made schedules silently vanish from the
					// list (users concluded deleted while still active).
					slog.Error("compliance schedule row scan failed", "id", id, "error", err)
					writeJSONError(w, http.StatusInternalServerError, "failed to read schedules")
					return
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(dataStr), &m); err != nil {
					slog.Error("compliance schedule row unmarshal failed", "id", id, "error", err)
					writeJSONError(w, http.StatusInternalServerError, "failed to read schedules")
					return
				}
				m["id"] = id
				schedules = append(schedules, m)
			}
			if err := rows.Err(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to read schedules")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"schedules": schedules})
			return
		}
		globalSchedules.mu.RLock()
		// (#638 R47) encode AFTER release: a stalled client pinned the
		// global lock and blocked every GET and PUT (#167/R67 canon).
		snapshot := append([]map[string]any{}, globalSchedules.schedules...)
		globalSchedules.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"schedules": snapshot})

	case http.MethodPost:
		var req struct {
			ReportType string   `json:"report_type"`
			Frequency  string   `json:"frequency"`
			Recipients []string `json:"recipients"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#701 R70) same-family canon as schedule_collect_handler (:60-63):
		// frequency whitelist (invalid falls back to weekly), report_type
		// length cap, recipients bounded. This face previously persisted
		// free text straight into JSONB.
		if req.Frequency != "daily" && req.Frequency != "weekly" && req.Frequency != "monthly" {
			req.Frequency = "weekly"
		}
		if len(req.ReportType) > 64 {
			writeJSONError(w, http.StatusBadRequest, "report_type exceeds 64 characters")
			return
		}
		if len(req.Recipients) > 100 {
			writeJSONError(w, http.StatusBadRequest, "recipients exceeds 100 entries")
			return
		}
		for _, rc := range req.Recipients {
			if len(rc) > 254 {
				writeJSONError(w, http.StatusBadRequest, "recipient exceeds 254 characters")
				return
			}
		}
		schedID := uuid.New().String()
		sched := map[string]any{
			"id":          schedID,
			"report_type": req.ReportType,
			"frequency":   req.Frequency,
			"recipients":  req.Recipients,
			"active":      true,
		}
		if s.pool != nil {
			dataJSON, _ := json.Marshal(sched)
			_, err := s.pool.Exec(r.Context(), `
				INSERT INTO compliance_schedules (id, tenant_id, data) VALUES ($1, $2, $3)`, schedID, tenantID, dataJSON)
			if err != nil {
				// Table might not exist — create it
				_, _ = s.pool.Exec(r.Context(), `
					CREATE TABLE IF NOT EXISTS compliance_schedules (
						id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000', data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT NOW()
					)`)
				_, err = s.pool.Exec(r.Context(), `INSERT INTO compliance_schedules (id, tenant_id, data) VALUES ($1, $2, $3)`, schedID, tenantID, dataJSON)
				if err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to save")
					return
				}
			}
		} else {
			globalSchedules.mu.Lock()
			globalSchedules.schedules = append(globalSchedules.schedules, sched)
			globalSchedules.mu.Unlock()
		}
		writeJSON(w, http.StatusCreated, sched)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if s.pool != nil {
			// (#112 R47) propagate the error and 404 on zero rows - the old
			// code returned 204 unconditionally (DB failure kept the schedule
			// firing; unknown ids were "deleted").
			ct, err := s.pool.Exec(r.Context(), `DELETE FROM compliance_schedules WHERE id = $1 AND tenant_id = $2`, id, tenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to delete schedule")
				return
			}
			if ct.RowsAffected() == 0 {
				writeJSONError(w, http.StatusNotFound, "schedule not found")
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		globalSchedules.mu.Lock()
		defer globalSchedules.mu.Unlock()
		for i, sc := range globalSchedules.schedules {
			if sc["id"] == id {
				globalSchedules.schedules = append(globalSchedules.schedules[:i], globalSchedules.schedules[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writeJSONError(w, http.StatusNotFound, "schedule not found")

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
