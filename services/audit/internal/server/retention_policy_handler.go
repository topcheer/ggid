package httpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RetentionPolicy defines a data retention rule for audit events.
type RetentionPolicy struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	EventType     string    `json:"event_type"`
	RetentionDays int       `json:"retention_days"`
	Action        string    `json:"action"`
	Description   string    `json:"description"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (s *HTTPServer) handleRetentionPolicies(w http.ResponseWriter, r *http.Request) {
	// (#665 R56) #635 canon + tenant isolation: a tenant-scoped token could
	// mint policies that delete its own audit trail.
	if r.Method != http.MethodGet && !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// SECURITY: Enforce tenant isolation — only show/modify caller's tenant policies.
	callerTenant := r.Header.Get("X-Tenant-ID")
	if callerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		// SECURITY: Force tenant filter to caller's tenant.
		tenantID := callerTenant
		var result []*RetentionPolicy
		if s.memMapRepo2 != nil {
			rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_retention_policies", tenantID, 1000)
			if err != nil {
				// (#621 R42) error was dropped: DB fault fabricated an empty 200
				// retention policies list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load retention policies")
				return
			}
			for _, row := range rows {
				if id != "" && amGetString(row, "id") != id {
					continue
				}
				if tenantID != "" && amGetString(row, "tenant_id") != tenantID {
					continue
				}
				result = append(result, &RetentionPolicy{
					ID: amGetString(row, "id"), TenantID: amGetString(row, "tenant_id"),
					EventType: amGetString(row, "event_type"), Action: amGetString(row, "action"),
					Description: amGetString(row, "description"),
				})
			}
		}
		if result == nil {
			result = []*RetentionPolicy{}
		}
		if id != "" && len(result) == 1 {
			writeJSON(w, http.StatusOK, result[0])
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": result, "count": len(result)})

	case http.MethodPost:
		var req struct {
			TenantID      string `json:"tenant_id"`
			EventType     string `json:"event_type"`
			RetentionDays int    `json:"retention_days"`
			Action        string `json:"action"`
			Description   string `json:"description"`
			Enabled       *bool  `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.EventType == "" {
			writeJSONError(w, http.StatusBadRequest, "event_type is required")
			return
		}
		if req.Action == "" {
			req.Action = "delete"
		}
		// (#R50 backlog, landed R51) bounds: retention_days=1 + action=delete
		// would purge the tenant's audit events older than one day on the
		// next executor run - require a sane minimum (30d) and cap (10y).
		if req.RetentionDays < 30 || req.RetentionDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "retention_days must be between 30 and 3650")
			return
		}
		switch req.Action {
		case "delete", "anonymize": // executor implements exactly these two
		default:
			writeJSONError(w, http.StatusBadRequest, "action must be delete or anonymize")
			return
		}
		// (#476 R267) description cap into the StoreJSON blob (sibling 1024).
		if len(req.Description) > 1024 {
			writeJSONError(w, http.StatusBadRequest, "description too long (max 1024)")
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		now := time.Now().UTC()
		p := &RetentionPolicy{
			ID: uuid.New().String(), TenantID: callerTenant, EventType: req.EventType,
			RetentionDays: req.RetentionDays, Action: req.Action,
			Description: req.Description, Enabled: enabled, CreatedAt: now, UpdatedAt: now,
		}
		if s.memMapRepo2 != nil {
			// (#66 R32) Fail-closed on persistence errors: previously a failed
			// store still returned 201 Created (phantom success).
			if err := s.memMapRepo2.StoreJSON(r.Context(), "audit_retention_policies", p.ID, map[string]any{
				"tenant_id": p.TenantID, "event_type": p.EventType,
				"retention_days": p.RetentionDays, "action": p.Action,
				"description": p.Description, "enabled": p.Enabled,
			}); err != nil {
				slog.Error("retention policy create: store failed", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "failed to persist policy")
				return
			}
		}
		writeJSON(w, http.StatusCreated, p)

	case http.MethodPut:
		var req struct {
			ID            string `json:"id"`
			EventType     string `json:"event_type"`
			RetentionDays int    `json:"retention_days"`
			Action        string `json:"action"`
			Description   string `json:"description"`
			Enabled       *bool  `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.ID == "" {
			req.ID = r.URL.Query().Get("id")
		}
		if req.ID == "" {
			writeJSONError(w, http.StatusBadRequest, "id is required")
			return
		}
		// (#476 R267) validate BEFORE any repo access - bounds do not need
		// the DB, and validating after the ownership load made the rejects
		// unreachable under store degradation (fail-closed 500 masked them).
		if req.RetentionDays < 30 || req.RetentionDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "retention_days must be between 30 and 3650")
			return
		}
		switch req.Action {
		case "delete", "anonymize":
		default:
			writeJSONError(w, http.StatusBadRequest, "action must be delete or anonymize")
			return
		}
		if len(req.Description) > 1024 {
			writeJSONError(w, http.StatusBadRequest, "description too long (max 1024)")
			return
		}
		if s.memMapRepo2 != nil {
			// Ownership check before overwrite (BOLA); preserve tenant_id.
			// (#66 R32) The GetJSON error is no longer swallowed: on a real DB
			// error the ownership comparison below was skipped entirely and the
			// overwrite proceeded with the CALLER's tenant_id embedded - a
			// silent cross-tenant hijack under degraded conditions. Missing key
			// (ErrNoRows) stays upsert-legal.
			existing, gerr := s.memMapRepo2.GetJSON(r.Context(), "audit_retention_policies", req.ID)
			if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
				slog.Error("retention policy update: load failed", "error", gerr)
				writeJSONError(w, http.StatusInternalServerError, "failed to load policy")
				return
			}
			if existing != nil {
				if et, _ := existing["tenant_id"].(string); et != "" && et != callerTenant {
					writeJSONError(w, http.StatusNotFound, "policy not found")
					return
				}
			}
			update := map[string]any{"tenant_id": callerTenant, "event_type": req.EventType, "retention_days": req.RetentionDays,
				"action": req.Action, "description": req.Description}
			if req.Enabled != nil {
				update["enabled"] = *req.Enabled
			}
			if serr := s.memMapRepo2.StoreJSON(r.Context(), "audit_retention_policies", req.ID, update); serr != nil {
				slog.Error("retention policy update: store failed", "error", serr)
				writeJSONError(w, http.StatusInternalServerError, "failed to persist policy")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "id": req.ID})

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id is required")
			return
		}
		if s.memMapRepo2 != nil {
			// Ownership check before delete (BOLA).
			// (#66 R32) Same fail-closed treatment as PUT: a swallowed GetJSON
			// error skipped the ownership check on the delete path too.
			existing, gerr := s.memMapRepo2.GetJSON(r.Context(), "audit_retention_policies", id)
			if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
				slog.Error("retention policy delete: load failed", "error", gerr)
				writeJSONError(w, http.StatusInternalServerError, "failed to load policy")
				return
			}
			if existing != nil {
				if et, _ := existing["tenant_id"].(string); et != "" && et != callerTenant {
					writeJSONError(w, http.StatusNotFound, "policy not found")
					return
				}
			}
			if derr := s.memMapRepo2.DeleteJSON(r.Context(), "audit_retention_policies", id); derr != nil {
				slog.Error("retention policy delete: delete failed", "error", derr)
				writeJSONError(w, http.StatusInternalServerError, "failed to delete policy")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

var _ = fmt.Sprintf
