package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
)

// BreakGlassRecord is an alias for the repository type, for JSON compatibility.
type BreakGlassRecord = repository.BreakGlassRecord

// SetBreakGlassRepo injects a DB-backed repository for break-glass records.
func (h *Handler) SetBreakGlassRepo(repo *repository.BreakGlassRepository) {
	h.breakGlassRepo = repo
}

// handleBreakGlass routes break-glass endpoints.
// GET  /api/v1/auth/break-glass/history — list records
// POST /api/v1/auth/break-glass/activate — activate emergency access
// hasAuthScope reports whether the gateway-injected X-Scopes header carries
// the target scope (comma-separated, case-insensitive - same shape as the
// org service's #94/#214 gate).
// hasAuthScopeIn is the []string form of hasAuthScope (#463 R260) - the
// delegation/wiring gates operate on parsed scope lists; join and reuse the
// canonical EqualFold matcher instead of hand-rolling case-sensitive loops.
func hasAuthScopeIn(scopes []string, target string) bool {
	return hasAuthScope(strings.Join(scopes, ","), target)
}

func hasAuthScope(scopesHeader, target string) bool {
	for _, s := range strings.Split(scopesHeader, ",") {
		if strings.EqualFold(strings.TrimSpace(s), target) {
			return true
		}
	}
	return false
}

func (h *Handler) handleBreakGlass(w http.ResponseWriter, r *http.Request) {
	// (#217 R86) break-glass activation and its history are privileged
	// operations on the compliance ledger - the gateway axes covered neither
	// prefix, so any tenant member (incl. Viewer) could forge records.
	scopes := r.Header.Get("X-Scopes")
	if !hasAuthScope(scopes, "platform:admin") && !hasAuthScope(scopes, "tenant:admin") {
		writeError(w, http.StatusForbidden, "admin scope required for break-glass operations")
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/history"):
		h.handleBreakGlassHistory(w, r)
	case strings.HasSuffix(r.URL.Path, "/activate"):
		h.handleBreakGlassActivate(w, r)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

// GET /api/v1/auth/break-glass/history
func (h *Handler) handleBreakGlassHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	if h.breakGlassRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	limit := 50
	records, err := h.breakGlassRepo.ListByTenant(r.Context(), tc.TenantID, limit)
	if err != nil {
		slog.Error("break-glass history error", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to query break-glass history")
		return
	}
	if records == nil {
		records = []*BreakGlassRecord{}
	}

	writeJSON(w, http.StatusOK, records)
}

type breakGlassActivateRequest struct {
	Reason          string `json:"reason"`
	Scope           string `json:"scope"`
	DurationMinutes int    `json:"duration_minutes"`
	UserID          string `json:"user_id"`
}

// POST /api/v1/auth/break-glass/activate
func (h *Handler) handleBreakGlassActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	var req breakGlassActivateRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Reason == "" {
		writeError(w, http.StatusBadRequest, "reason is required for break-glass activation")
		return
	}
	if req.DurationMinutes <= 0 || req.DurationMinutes > 480 {
		req.DurationMinutes = 60 // default 1h, max 8h
	}

	// (#217 R86) attribution integrity: the requester is ALWAYS the
	// gateway-JWT-verified X-User-ID. The previous body user_id override let
	// any caller forge records attributed to another user.
	var requesterID uuid.UUID
	if uidStr := r.Header.Get("X-User-ID"); uidStr != "" {
		requesterID, err = uuid.Parse(uidStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid user context")
			return
		}
	}
	if requesterID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "user_id is required")
		return
	}

	if h.breakGlassRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	rec := &BreakGlassRecord{
		ID:              uuid.New(),
		TenantID:        tc.TenantID,
		Requester:       requesterID,
		RequesterName:   r.Header.Get("X-User-Name"),
		Reason:          req.Reason,
		Scope:           req.Scope,
		DurationMinutes: req.DurationMinutes,
		ActivatedAt:     time.Now(),
		Status:          "active",
	}

	if err := h.breakGlassRepo.Create(r.Context(), rec); err != nil {
		slog.Error("break-glass activate error", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to activate break-glass")
		return
	}

	// Audit: break-glass activated with structured privileged operation context (KB-279).
	h.publishAuditEventWithMeta(r,
		"break_glass.activate", "success",
		"privileged_operation", "break-glass activation", rec.ID,
		map[string]any{
			"op_type":         "break_glass",
			"operator_id":     requesterID,
			"operator_name":   rec.RequesterName,
			"target_resource": req.Scope,
			"elevated_role":   "break_glass",
			"reason":          req.Reason,
			"duration_min":    req.DurationMinutes,
			"scopes_before":   []string{},
			"scopes_after":    []string{"break_glass:" + req.Scope},
			"scopes_delta":    []string{"+" + req.Scope},
		},
	)

	// In production, send SOC webhook notification here.
	slog.Warn("BREAK-GLASS activated", "user_id", requesterID, "tenant_id", tc.TenantID, "reason", req.Reason, "scope", req.Scope, "duration_min", req.DurationMinutes)

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":               rec.ID,
		"status":           rec.Status,
		"activated_at":     rec.ActivatedAt,
		"duration_minutes": rec.DurationMinutes,
	})
}
