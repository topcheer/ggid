package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// LifecycleRule defines an automated user lifecycle action.
type LifecycleRule struct {
	ID         string            `json:"id"`
	TenantID   string            `json:"tenant_id"`
	Name       string            `json:"name"`
	Trigger    string            `json:"trigger"` // joiner, mover, leaver
	Conditions map[string]any    `json:"conditions,omitempty"`
	Actions    []LifecycleAction `json:"actions"`
	Enabled    bool              `json:"enabled"`
	CreatedAt  time.Time         `json:"created_at"`
}

// LifecycleAction represents a single action in a lifecycle rule.
type LifecycleAction struct {
	Type   string         `json:"type"` // assign_role, revoke_access, notify_manager
	Params map[string]any `json:"params,omitempty"`
}

// POST /api/v1/users/lifecycle/rules          — create rule
// GET  /api/v1/users/lifecycle/rules          — list rules
// GET  /api/v1/users/{id}/lifecycle-preview   — preview applicable rules for user
func (h *HTTPHandler) handleLifecycleRules(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R17 P1): Require tenant context from verified header.
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		// Try injecting from X-Tenant-ID header.
		tidStr := r.Header.Get("X-Tenant-ID")
		tid, perr := uuid.Parse(tidStr)
		if tidStr == "" || perr != nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		tc = &ggidtenant.Context{TenantID: tid, IsolationLevel: ggidtenant.IsolationShared}
		r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
	}
	tenantIDStr := tc.TenantID.String()

	switch r.Method {
	case http.MethodPost:
		var req struct {
			TenantID   string            `json:"tenant_id"`
			Name       string            `json:"name"`
			Trigger    string            `json:"trigger"`
			Conditions map[string]any    `json:"conditions"`
			Actions    []LifecycleAction `json:"actions"`
			Enabled    *bool             `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Name == "" || req.Trigger == "" {
			writeJSONError(w, http.StatusBadRequest, "name and trigger are required")
			return
		}
		if req.Trigger != "joiner" && req.Trigger != "mover" && req.Trigger != "leaver" {
			writeJSONError(w, http.StatusBadRequest, "trigger must be joiner, mover, or leaver")
			return
		}
		// (#269 R109) schema validation: conditions/actions were persisted
		// verbatim (arbitrary depth/size JSONB now that the table went live
		// in #266) - the action-type whitelist existed only in a comment.
		if len(req.Name) > 255 {
			writeJSONError(w, http.StatusBadRequest, "name must be at most 255 characters")
			return
		}
		if len(req.Actions) > 50 {
			writeJSONError(w, http.StatusBadRequest, "at most 50 actions per rule")
			return
		}
		for _, a := range req.Actions {
			switch a.Type {
			case "assign_role", "revoke_access", "notify_manager":
			default:
				writeJSONError(w, http.StatusBadRequest, "invalid action type: "+a.Type+" (allowed: assign_role, revoke_access, notify_manager)")
				return
			}
		}
		if len(req.Conditions) > 20 {
			writeJSONError(w, http.StatusBadRequest, "at most 20 conditions per rule")
			return
		}
		for k, v := range req.Conditions {
			if len(k) > 100 {
				writeJSONError(w, http.StatusBadRequest, "condition keys must be at most 100 characters")
				return
			}
			switch v.(type) {
			case string, bool, float64, int, nil:
			default:
				writeJSONError(w, http.StatusBadRequest, "condition values must be scalars (string, number, or boolean): "+k)
				return
			}
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		rule := &LifecycleRule{
			ID:         uuid.New().String(),
			TenantID:   tenantIDStr,
			Name:       req.Name,
			Trigger:    req.Trigger,
			Conditions: req.Conditions,
			Actions:    req.Actions,
			Enabled:    enabled,
			CreatedAt:  time.Now().UTC(),
		}
		// Persist to PG via identityPolicyMap.
		if h.identityPolicyMap != nil {
			data := map[string]any{
				"tenant_id": rule.TenantID, "name": rule.Name, "trigger": rule.Trigger,
				"conditions": rule.Conditions, "actions": rule.Actions,
				"enabled": rule.Enabled, "created_at": rule.CreatedAt,
			}
			if err := h.identityPolicyMap.Store(r.Context(), "lifecycle_rules_store", rule.ID, data); err != nil {
				// (#641 R48) POST dropped the Store error while the sibling GET
				// already fails honestly (#465) - asymmetric leftover.
				writeServiceError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusCreated, rule)

	case http.MethodGet:
		trigger := r.URL.Query().Get("trigger")
		// SECURITY (R17 P1): Always filter by caller's tenant — the
		// previous query-only filter returned all tenants when empty.
		var rules []*LifecycleRule
		if h.identityPolicyMap != nil {
			rows, lerr := h.identityPolicyMap.List(r.Context(), "lifecycle_rules_store")
			if lerr != nil {
				// (#465 R259 sibling, sa-174 census) fabricated-success fix.
				writeJSONError(w, http.StatusInternalServerError, "failed to list lifecycle rules")
				return
			}
			for _, row := range rows {
				rl := &LifecycleRule{
					ID:         getString(row, "id"),
					TenantID:   getString(row, "tenant_id"),
					Name:       getString(row, "name"),
					Trigger:    getString(row, "trigger"),
					Conditions: getMap(row, "conditions"),
					Enabled:    getBool(row, "enabled"),
				}
				if rl.TenantID != tenantIDStr {
					continue
				}
				if trigger != "" && rl.Trigger != trigger {
					continue
				}
				rules = append(rules, rl)
			}
		}
		if rules == nil {
			rules = []*LifecycleRule{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "count": len(rules)})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// GET /api/v1/users/{id}/lifecycle-preview — preview applicable rules for a user.
func (h *HTTPHandler) handleLifecyclePreview(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "user not found")
		return
	}

	// Determine which triggers apply based on user status
	var applicableTriggers []string
	switch string(user.Status) {
	case "pending", "invited":
		applicableTriggers = []string{"joiner"}
	case "active":
		applicableTriggers = []string{"mover"}
	case "disabled", "deprovisioned":
		applicableTriggers = []string{"leaver"}
	default:
		applicableTriggers = []string{"joiner", "mover", "leaver"}
	}

	// Load rules from PG.
	var applicableRules []*LifecycleRule
	if h.identityPolicyMap != nil {
		// (#266 R108) tenant predicate for the newly-live table.
		tenantIDStr := ""
		if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
			tenantIDStr = tc.TenantID.String()
		}
		rows, lerr := h.identityPolicyMap.List(r.Context(), "lifecycle_rules_store")
		if lerr != nil {
			// (#465 R259 sibling, sa-174 census) fabricated-success fix.
			writeJSONError(w, http.StatusInternalServerError, "failed to list lifecycle rules")
			return
		}
		for _, row := range rows {
			rl := &LifecycleRule{
				ID:      getString(row, "id"),
				Name:    getString(row, "name"),
				Trigger: getString(row, "trigger"),
				Enabled: getBool(row, "enabled"),
			}
			// (#266 R108) this List went live with the allowlist fix - it
			// lacked the tenant predicate its sibling at the GET handler has
			// (R17 P1); without this, enabling the table would have exposed
			// other tenants' rule names and triggers.
			if getString(row, "tenant_id") != tenantIDStr {
				continue
			}
			if !rl.Enabled {
				continue
			}
			for _, t := range applicableTriggers {
				if rl.Trigger == t {
					applicableRules = append(applicableRules, rl)
					break
				}
			}
		}
	}
	if applicableRules == nil {
		applicableRules = []*LifecycleRule{}
	}

	// Build preview actions
	previewActions := []map[string]any{}
	for _, rl := range applicableRules {
		for _, a := range rl.Actions {
			previewActions = append(previewActions, map[string]any{
				"rule_id":       rl.ID,
				"rule_name":     rl.Name,
				"trigger":       rl.Trigger,
				"action":        a.Type,
				"params":        a.Params,
				"would_execute": true,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":      userID.String(),
		"username":     user.Username,
		"status":       string(user.Status),
		"triggers":     applicableTriggers,
		"rules":        applicableRules,
		"actions":      previewActions,
		"action_count": len(previewActions),
	})
}

// --- helpers for JSONB row access ---

func getString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

func getBool(m map[string]any, key string) bool {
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

func getMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if mp, ok := v.(map[string]any); ok {
			return mp
		}
	}
	return nil
}
