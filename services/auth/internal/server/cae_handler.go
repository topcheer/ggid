package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
)

func (h *Handler) SetCAERepo(repo *repository.CAERepository) {
	h.caeRepo = repo
}

// handleCAE handles GET /cae/status, POST /cae/run, GET /cae/log, and trigger CRUD.
// (#778 R502) trigger event/action vocabulary - mirrors the console
// dropdowns (TRIGGER_EVENTS/TRIGGER_ACTIONS). Out-of-vocab values were
// persisted as silently-dead configuration the operator believed active.
var caeTriggerEvents = map[string]bool{
	"device_change": true, "ip_change": true, "risk_spike": true,
	"policy_match": true, "token_expiry": true,
}

var caeTriggerActions = map[string]bool{
	"revoke": true, "step_up": true, "challenge": true, "continue": true,
}

func validCAETrigger(event, action, condition string) bool {
	if !caeTriggerEvents[event] || !caeTriggerActions[action] {
		return false
	}
	if len(event) > 64 || len(action) > 64 || len(condition) > 256 {
		return false
	}
	return true
}

func (h *Handler) handleCAE(w http.ResponseWriter, r *http.Request) {
	// (#309 R126) the CAE control surface (trigger CRUD + manual run)
	// drives the scanner that revokes sessions - admin-only. Status/log
	// reads stay any-auth.
	if r.Method != http.MethodGet && !hasAdminScope(r) {
		errors.WriteSimpleAPIError(w, http.StatusForbidden, "FORBIDDEN", "admin scope required")
		return
	}
	// Route to trigger management if path matches.
	if strings.HasPrefix(r.URL.Path, "/api/v1/auth/cae/triggers") {
		h.caeTriggers(w, r)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/auth/cae/status" && r.Method == http.MethodGet:
		h.caeStatus(w, r)
	case r.URL.Path == "/api/v1/auth/cae/run" && r.Method == http.MethodPost:
		h.caeRun(w, r)
	case r.URL.Path == "/api/v1/auth/cae/log" && r.Method == http.MethodGet:
		h.caeLog(w, r)
	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// caeTriggers handles CRUD for CAE monitoring triggers.
func (h *Handler) caeTriggers(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		if h.caeRepo == nil {
			writeJSON(w, http.StatusOK, map[string]any{"triggers": []any{}})
			return
		}
		triggers, err := h.caeRepo.ListTriggers(r.Context(), tc.TenantID)
		if err != nil {
			errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to list triggers")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"triggers": triggers})

	case http.MethodPost:
		var req struct {
			Event     string `json:"event"`
			Condition string `json:"condition"`
			Action    string `json:"action"`
			Enabled   *bool  `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "invalid JSON")
			return
		}
		if req.Event == "" || req.Action == "" {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "event and action required")
			return
		}
		if !validCAETrigger(req.Event, req.Action, req.Condition) {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "unknown event/action or field too long")
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		trigger := &repository.CAETrigger{
			ID:        uuid.New(),
			TenantID:  tc.TenantID,
			Event:     req.Event,
			Condition: req.Condition,
			Action:    req.Action,
			Enabled:   enabled,
		}
		if h.caeRepo != nil {
			if err := h.caeRepo.CreateTrigger(r.Context(), trigger); err != nil {
				errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to create trigger")
				return
			}
		}
		writeJSON(w, http.StatusCreated, trigger)

	case http.MethodPut:
		triggerIDStr := r.URL.Query().Get("id")
		if triggerIDStr == "" {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "id query param required")
			return
		}
		triggerID, parseErr := uuid.Parse(triggerIDStr)
		if parseErr != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "invalid trigger id")
			return
		}
		var req struct {
			Event     string `json:"event"`
			Condition string `json:"condition"`
			Action    string `json:"action"`
			Enabled   *bool  `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "invalid JSON")
			return
		}
		// (#395 R203) same required-field contract as the create arm just
		// above: the PUT used to accept an empty event/action and persist
		// dead triggers that never match any event.
		if req.Event == "" || req.Action == "" {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "event and action required")
			return
		}
		// (#778 R502) PUT gets the same vocabulary gate as POST.
		if !validCAETrigger(req.Event, req.Action, req.Condition) {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "unknown event/action or field too long")
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		if h.caeRepo != nil {
			if err := h.caeRepo.UpdateTrigger(r.Context(), tc.TenantID, triggerID, req.Event, req.Condition, req.Action, enabled); err != nil {
				errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to update trigger")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})

	case http.MethodDelete:
		triggerIDStr := r.URL.Query().Get("id")
		if triggerIDStr == "" {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "id query param required")
			return
		}
		triggerID, parseErr := uuid.Parse(triggerIDStr)
		if parseErr != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, string(errors.ErrInvalidArgument), "invalid trigger id")
			return
		}
		if h.caeRepo != nil {
			if err := h.caeRepo.DeleteTrigger(r.Context(), tc.TenantID, triggerID); err != nil {
				errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to delete trigger")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// caeStatus returns summary stats for recent CAE evaluations.
func (h *Handler) caeStatus(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}

	if h.caeRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"last_run":          nil,
			"total_evaluations": 0,
			"by_action":         map[string]int{},
			"message":           "CAE engine not configured",
		})
		return
	}

	// (#949 R55) do not fold the query error into zero-counts: an operator
	// seeing total_evaluations:0 during an incident must be able to tell
	// "no evaluations" from "stats query failed".
	byAction, err := h.caeRepo.CountByAction(r.Context(), tc.TenantID, 15)
	if err != nil {
		slog.Error("CAE: status CountByAction failed", "tenant_id", tc.TenantID, "error", err)
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to query CAE statistics")
		return
	}
	total := 0
	for _, c := range byAction {
		total += c
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"last_15_min":       byAction,
		"total_evaluations": total,
		"by_action":         byAction,
	})
}

// caeRun triggers a manual CAE evaluation sweep.
// In production the background cron job runs the same sweep every 15 minutes
// (StartCAEScanner); this endpoint is the operator's "sweep NOW" lever for
// incident response.
// With a DB pool, it scans active sessions and re-evaluates CAP policies
// via the same runCAESweep the cron uses. (#949 R55) the old body never
// scanned anything: it logged one synthetic action:"allow" evaluation for
// SessionID "manual-sweep" and answered 200 "CAE sweep completed",
// giving an operator responding to a security incident the illusion that
// stolen sessions had been re-evaluated (real revocation then waited for
// the next cron tick).
func (h *Handler) caeRun(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}

	if h.caeRepo == nil || h.capRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"evaluated": 0,
			"revoked":   0,
			"message":   "CAE engine not configured (nil pool)",
		})
		return
	}

	// (#949 R55) run the REAL sweep (the cron's runCAESweep): query active
	// sessions, EvaluateSessionForCAE each, soft-revoke denies + publish
	// audit events. Manual "sweep now" no longer returns a synthetic success.
	if h.pool != nil {
		evaluated, denied := h.runCAESweep(r.Context(), h.pool)
		writeJSON(w, http.StatusOK, map[string]any{
			"evaluated": evaluated,
			"revoked":   denied,
			"step_up":   0,
			"run_at":    time.Now(),
			"message":   "CAE sweep completed",
		})
		return
	}

	// No pool (test/dev): degrade honestly instead of fabricating an allow
	// evaluation and a "completed" claim (#949).
	slog.Warn("CAE: manual sweep requested but no DB pool wired - no sessions evaluated",
		"tenant_id", tc.TenantID)
	writeJSON(w, http.StatusOK, map[string]any{
		"evaluated": 0,
		"revoked":   0,
		"message":   "CAE sweep unavailable: no database connection",
	})
}

// caeLog returns recent CAE evaluation records.
func (h *Handler) caeLog(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}

	if h.caeRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	limit := 50
	records, err := h.caeRepo.ListByTenant(r.Context(), tc.TenantID, limit)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to retrieve CAE log")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

// EvaluateSessionForCAE is the programmatic API for the cron sweeper.
// It evaluates a single session against CAP policies and logs the result.
// Returns the action determined by CAP evaluation.
func (h *Handler) EvaluateSessionForCAE(ctx context.Context, tenantID uuid.UUID, sessionID, userID, ip string, riskScore int) string {
	if h.capRepo == nil {
		return "allow"
	}
	// (R65) fetch-then-evaluate split: the sweep prefetches the policy
	// list once per tenant and calls evaluateSessionAgainstPolicies
	// directly; this single-session wrapper keeps the fetch for manual
	// callers. On a fetch error the session evaluates as allow - the
	// fail-open semantics Evaluate already had (err -> ActionAllow).
	policies, err := h.capRepo.ListByTenant(ctx, tenantID)
	if err != nil {
		policies = nil
	}
	return h.evaluateSessionAgainstPolicies(ctx, tenantID, sessionID, userID, ip, riskScore, policies)
}

// evaluateSessionAgainstPolicies evaluates one session against an already
// fetched tenant policy list and logs the evaluation. Shared by the sweep
// (prefetched policies) and EvaluateSessionForCAE (fresh fetch).
func (h *Handler) evaluateSessionAgainstPolicies(ctx context.Context, tenantID uuid.UUID, sessionID, userID, ip string, riskScore int, policies []*repository.ConditionalAccessPolicy) string {
	evalCtx := repository.EvalContext{
		IPAddress:  ip,
		RiskScore:  riskScore,
		AuthMethod: "session",
	}

	action, policy := repository.EvaluateAgainst(policies, evalCtx)

	// Log evaluation.
	if h.caeRepo != nil {
		eval := &repository.CAEEvaluation{
			ID:        uuid.New(),
			TenantID:  tenantID,
			SessionID: sessionID,
			UserID:    userID,
			Action:    action,
			IPAddress: ip,
			RiskScore: riskScore,
		}
		if policy != nil {
			eval.PolicyName = policy.Name
		}
		_ = h.caeRepo.LogEvaluation(ctx, eval)
	}

	return action
}
