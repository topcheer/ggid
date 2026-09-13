package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// ConditionalAccessPolicy defines rules evaluated on every auth attempt.
type ConditionalAccessPolicy struct {
	ID         string         `json:"id"`
	TenantID   string         `json:"tenant_id"`
	Name       string         `json:"name"`
	Conditions map[string]any `json:"conditions"`
	Actions    map[string]any `json:"actions,omitempty"`
	Action     string         `json:"action"` // top-level convenience: value of actions["action"]
	Enabled    bool           `json:"enabled"`
	Priority   int            `json:"priority"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// POST/GET/PUT/DELETE /api/v1/policies/conditional-access
func (s *HTTPServer) handleConditionalAccess(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")

	switch r.Method {
	case http.MethodPost:
		var req struct {
			TenantID   string         `json:"tenant_id"`
			Name       string         `json:"name"`
			Conditions map[string]any `json:"conditions"`
			Actions    map[string]any `json:"actions"`
			Action     string         `json:"action"` // singular convenience: "block" / "require_mfa" / "deny"
			Enabled    *bool          `json:"enabled"`
			Priority   int            `json:"priority"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "name is required")
			return
		}
		if req.Conditions == nil {
			req.Conditions = map[string]any{}
		}
		if req.Actions == nil {
			if req.Action != "" {
				req.Actions = map[string]any{"action": req.Action}
			} else {
				req.Actions = map[string]any{"action": "deny"}
			}
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		now := time.Now().UTC()
		actionStr := req.Action
		if actionStr == "" {
			if a, ok := req.Actions["action"].(string); ok {
				actionStr = a
			}
		}
		// SECURITY (#210 R82): the action drives login-time enforcement in
		// the oauth password grant. An unknown value must never be stored -
		// the enforcement side fails closed on it (blocking logins), so a
		// typo has to be rejected at the door instead.
		if !validCAPAction(actionStr) {
			writeJSONError(w, http.StatusBadRequest, "action must be one of: block, deny, require_mfa, allow")
			return
		}
		// SECURITY: Force tenant_id from caller context, ignore request body value.
		callerTenantID := tenantIDFromHeader(r)
		if callerTenantID == uuid.Nil {
			writeJSONError(w, http.StatusBadRequest, "tenant_id is required")
			return
		}
		// (#552 C8c R318) priority drives login-time evaluation ordering;
		// the sibling main-policy path enforces int32 (policy_service.go).
		if req.Priority < math.MinInt32 || req.Priority > math.MaxInt32 {
			writeJSONError(w, http.StatusBadRequest, "priority out of int32 range")
			return
		}
		p := &ConditionalAccessPolicy{
			ID: uuid.New().String(), TenantID: callerTenantID.String(), Name: req.Name,
			Conditions: req.Conditions, Actions: req.Actions, Action: actionStr,
			Enabled: enabled, Priority: req.Priority, CreatedAt: now, UpdatedAt: now,
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "conditional_access_store", p.ID, map[string]any{
				"tenant_id": p.TenantID, "name": p.Name, "conditions": p.Conditions,
				"actions": p.Actions, "enabled": p.Enabled, "priority": p.Priority,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, p)

	case http.MethodGet:
		// SECURITY: Force tenant_id from caller, ignore query param spoofing.
		callerTenantID := tenantIDFromHeader(r)
		if callerTenantID == uuid.Nil {
			writeJSONError(w, http.StatusBadRequest, "tenant_id is required")
			return
		}
		var result []*ConditionalAccessPolicy
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "conditional_access_store")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			for _, row := range rows {
				p := &ConditionalAccessPolicy{
					ID: pmGetString(row, "id"), TenantID: pmGetString(row, "tenant_id"),
					Name: pmGetString(row, "name"), Conditions: pmGetMap(row, "conditions"),
					Actions: pmGetMap(row, "actions"), Enabled: pmGetBool(row, "enabled"),
				}
				if acts := pmGetMap(row, "actions"); acts != nil {
					if a, ok := acts["action"].(string); ok {
						p.Action = a
					}
				}
				if id != "" && p.ID != id {
					continue
				}
				if callerTenantID.String() != p.TenantID {
					continue
				}
				result = append(result, p)
			}
		}
		if result == nil {
			result = []*ConditionalAccessPolicy{}
		}
		if id != "" && len(result) == 1 {
			writeJSON(w, http.StatusOK, result[0])
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": result, "count": len(result)})

	case http.MethodPut:
		var req struct {
			ID         string         `json:"id"`
			Name       string         `json:"name"`
			Conditions map[string]any `json:"conditions"`
			Actions    map[string]any `json:"actions"`
			Enabled    *bool          `json:"enabled"`
			Priority   int            `json:"priority"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.ID == "" {
			req.ID = id
		}
		if req.ID == "" {
			writeJSONError(w, http.StatusBadRequest, "id is required")
			return
		}
		// SECURITY (#210 R82): same allowlist as POST - the PUT replaces the
		// actions map wholesale, so its action value is validated too.
		if req.Actions != nil {
			act := ""
			if a, ok := req.Actions["action"].(string); ok {
				act = a
			}
			if !validCAPAction(act) {
				writeJSONError(w, http.StatusBadRequest, "action must be one of: block, deny, require_mfa, allow")
				return
			}
		}
		if s.policyMap != nil {
			// SECURITY: Verify policy belongs to caller's tenant before update.
			callerTenantID := tenantIDFromHeader(r)
			existing, _ := s.policyMap.Get(r.Context(), "conditional_access_store", req.ID)
			if existing != nil {
				if pmGetString(existing, "tenant_id") != callerTenantID.String() {
					writeJSONError(w, http.StatusNotFound, "policy not found")
					return
				}
			}
			// (#210 R82 follow-up, sa-51) Store replaces the row wholesale;
			// a PUT without an actions map (e.g. rename-only) must preserve
			// the existing actions instead of wiping them to null - a null
			// action fails closed to block at enforcement, so a rename would
			// otherwise lock out every matching login.
			actions := req.Actions
			if actions == nil && existing != nil {
				if am := pmGetMap(existing, "actions"); am != nil {
					actions = am
				}
			}
			update := map[string]any{"name": req.Name, "conditions": req.Conditions,
				"actions": actions, "priority": req.Priority, "tenant_id": callerTenantID.String()}
			if req.Enabled != nil {
				update["enabled"] = *req.Enabled
			}
			storeErr := s.policyMap.Store(r.Context(), "conditional_access_store", req.ID, update)
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "id": req.ID})

	case http.MethodDelete:
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id is required")
			return
		}
		if s.policyMap != nil {
			// SECURITY: Verify policy belongs to caller's tenant before delete.
			callerTenantID := tenantIDFromHeader(r)
			if existing, _ := s.policyMap.Get(r.Context(), "conditional_access_store", id); existing != nil {
				if pmGetString(existing, "tenant_id") != callerTenantID.String() {
					writeJSONError(w, http.StatusNotFound, "policy not found")
					return
				}
			}
			storeErr := s.policyMap.Delete(r.Context(), "conditional_access_store", id)
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// POST /api/v1/policies/conditional-access/evaluate
// Evaluates all enabled CAE policies against the given context.
// Request: { "tenant_id": "...", "context": { "username": "...", "ip": "...", ... } }
// Response: { "action": "allow|block|deny|require_mfa", "matched_policy": "..." }
func (s *HTTPServer) handleConditionalAccessEvaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		TenantID string         `json:"tenant_id"`
		Context  map[string]any `json:"context"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// SECURITY (R21 P1): tenant from verified header — body tenant_id
	// previously allowed cross-tenant CAE evaluation.
	tenantID, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	action, matched, evalErr := s.EvaluateConditionalAccess(tenantID, req.Context)
	if evalErr != nil {
		// (#622 R42) cannot evaluate = honest 500, never a fabricated allow.
		writeJSONError(w, http.StatusInternalServerError, "failed to evaluate conditional access")
		return
	}
	resp := map[string]any{"action": action}
	if matched != nil {
		resp["matched_policy"] = matched.Name
		resp["policy_id"] = matched.ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// EvaluateConditionalAccess (method on HTTPServer) checks all enabled policies
// against the given context. Returns the first matching policy's action or "allow".
func (s *HTTPServer) EvaluateConditionalAccess(tenantID string, ctxMap map[string]any) (action string, matchedPolicy *ConditionalAccessPolicy, err error) {
	if s.policyMap == nil {
		return "allow", nil, nil
	}
	rows, err := s.policyMap.List(context.Background(), "conditional_access_store")
	if err != nil {
		// (#622 R42) the error was dropped and an empty row set fell
		// through as "no policies match" = fail-open allow on DB fault.
		// Evaluation failure is now surfaced; the caller answers 500
		// instead of fabricating an allow verdict.
		return "", nil, err
	}
	for _, row := range rows {
		enabled := pmGetBool(row, "enabled")
		if !enabled {
			continue
		}
		pTenantID := pmGetString(row, "tenant_id")
		if tenantID != "" && pTenantID != "" && pTenantID != tenantID {
			continue
		}
		actStr := ""
		if acts := pmGetMap(row, "actions"); acts != nil {
			if a, ok := acts["action"].(string); ok {
				actStr = a
			}
		}
		// (#210 R82) never propagate an unrecognized action verbatim to the
		// /evaluate consumer - normalize fail-closed, mirroring the oauth
		// password-grant enforcement.
		if !validCAPAction(actStr) {
			actStr = "block"
		}
		conds := pmGetMap(row, "conditions")
		if len(conds) == 0 {
			return actStr, &ConditionalAccessPolicy{
				ID: pmGetString(row, "id"), TenantID: pTenantID,
				Name: pmGetString(row, "name"), Action: actStr,
			}, nil
		}
		matched := true
		for k, v := range conds {
			if ctxVal, ok := ctxMap[k]; ok {
				if fmt.Sprintf("%v", v) != fmt.Sprintf("%v", ctxVal) {
					matched = false
					break
				}
			}
		}
		if matched {
			return actStr, &ConditionalAccessPolicy{
				ID: pmGetString(row, "id"), TenantID: pTenantID,
				Name: pmGetString(row, "name"), Action: actStr,
			}, nil
		}
	}
	return "allow", nil, nil
}

// EvaluateConditionalAccess checks all enabled policies against the given context.
// Returns the first matching policy's action or "allow" if none match.
// Note: currently always returns "allow" — policies are loaded from DB at request time.
func EvaluateConditionalAccess(tenantID string, ctx map[string]any) (action string, matchedPolicy *ConditionalAccessPolicy) {
	return "allow", nil
}

// validCAPAction (#210 R82) is the conditional-access action allowlist.
// Enforcement (oauth password grant) recognizes exactly these; anything
// else stored would fail closed there, so writes are rejected here.
func validCAPAction(a string) bool {
	switch a {
	case "block", "deny", "require_mfa", "allow":
		return true
	}
	return false
}

// --- policy map helpers ---

// rowMatchesTenant (#571 F3 R326) strict tenant guard mirroring the
// approval_handler convention: only rows whose tenant_id equals the caller
// tenant are served; unattributed/foreign rows are invisible (R322
// legacy-unattributed rule).
func rowMatchesTenant(row map[string]any, tenant string) bool {
	return row != nil && pmGetString(row, "tenant_id") == tenant
}

func pmGetString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

func pmGetBool(m map[string]any, key string) bool {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case bool:
			return val
		case string:
			return val == "true"
		}
	}
	return false
}

func pmGetMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if mp, ok := v.(map[string]any); ok {
			return mp
		}
	}
	return nil
}
