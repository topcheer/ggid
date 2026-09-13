package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// SoDRulePair defines a mutually exclusive role pair.
type SoDRulePair struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	RoleA       string    `json:"role_a"`
	RoleB       string    `json:"role_b"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

// POST/GET/PUT/DELETE /api/v1/policies/sod/rules
func (s *HTTPServer) handleSoDRules(w http.ResponseWriter, r *http.Request) {
	// (#181 R72) the bare alias /api/v1/sod/rules+conflicts sat outside every
	// admin gate (gateway AdminOnlyPaths/defaultAdminPrefixes + in-service
	// checks all missed it) while sharing this handler with the gated twin
	// under /api/v1/policies. SoD rules are compliance controls - gate the
	// shared handler (platform:admin, same stance as the JIT/access-request
	// siblings).
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	id := r.URL.Query().Get("id")

	switch r.Method {
	case http.MethodPost:
		var req struct {
			TenantID    string `json:"tenant_id"`
			RoleA       string `json:"role_a"`
			RoleB       string `json:"role_b"`
			Description string `json:"description"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.RoleA == "" || req.RoleB == "" {
			writeJSONError(w, http.StatusBadRequest, "role_a and role_b are required")
			return
		}
		rule := &SoDRulePair{
			ID: uuid.New().String(), TenantID: callerTenant(r), RoleA: req.RoleA,
			RoleB: req.RoleB, Description: req.Description, Enabled: true,
			CreatedAt: time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_sod_rule_pairs", rule.ID, map[string]any{
				"tenant_id": rule.TenantID, "role_a": rule.RoleA, "role_b": rule.RoleB,
				"description": rule.Description, "enabled": rule.Enabled,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, rule)

	case http.MethodGet:
		tenantID, tok := requireTenantHeader(w, r)
		if !tok {
			return
		}
		var result []*SoDRulePair
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_sod_rule_pairs")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			for _, row := range rows {
				rl := &SoDRulePair{
					ID: pmGetString(row, "id"), TenantID: pmGetString(row, "tenant_id"),
					RoleA: pmGetString(row, "role_a"), RoleB: pmGetString(row, "role_b"),
					Description: pmGetString(row, "description"), Enabled: pmGetBool(row, "enabled"),
				}
				if id != "" && rl.ID != id {
					continue
				}
				if tenantID != "" && rl.TenantID != tenantID {
					continue
				}
				result = append(result, rl)
			}
		}
		if result == nil {
			result = []*SoDRulePair{}
		}
		if id != "" && len(result) == 1 {
			writeJSON(w, http.StatusOK, result[0])
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": result, "count": len(result)})

	case http.MethodPut:
		var req struct {
			ID          string `json:"id"`
			RoleA       string `json:"role_a"`
			RoleB       string `json:"role_b"`
			Description string `json:"description"`
			Enabled     *bool  `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.ID == "" {
			req.ID = id
		}
		if s.policyMap != nil {
			// (#181 R72) read-back + ownership: PUT previously stored the
			// caller's partial map as a whole-JSONB replacement keyed by ANY id
			// - a cross-tenant caller could overwrite another tenant's rule AND
			// the update dropped tenant_id/created_at (ownership erased).
			existing, found := s.findSoDRule(r, req.ID)
			if !found {
				writeJSONError(w, http.StatusNotFound, "rule not found")
				return
			}
			if existing["tenant_id"] != callerTenant(r) {
				writeJSONError(w, http.StatusNotFound, "rule not found") // no cross-tenant oracle
				return
			}
			update := map[string]any{
				"tenant_id":  existing["tenant_id"],
				"created_at": existing["created_at"],
				"role_a":     req.RoleA, "role_b": req.RoleB,
				"description": req.Description,
			}
			if req.Enabled != nil {
				update["enabled"] = *req.Enabled
			} else {
				update["enabled"] = existing["enabled"]
			}
			storeErr := s.policyMap.Store(r.Context(), "policy_sod_rule_pairs", req.ID, update)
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
			// (#181 R72) ownership read-back before delete (was: any id).
			existing, found := s.findSoDRule(r, id)
			if !found || existing["tenant_id"] != callerTenant(r) {
				writeJSONError(w, http.StatusNotFound, "rule not found")
				return
			}
			storeErr := s.policyMap.Delete(r.Context(), "policy_sod_rule_pairs", id)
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

// findSoDRule loads one raw sod rule row by id (nil map when absent).
// (#181 R72) shared by the PUT/DELETE ownership read-backs.
func (s *HTTPServer) findSoDRule(r *http.Request, id string) (map[string]any, bool) {
	if s.policyMap == nil || id == "" {
		return nil, false
	}
	rows, err := s.policyMap.List(r.Context(), "policy_sod_rule_pairs")
	if err != nil {
		return nil, false
	}
	for _, row := range rows {
		if pmGetString(row, "id") == id {
			return row, true
		}
	}
	return nil, false
}
