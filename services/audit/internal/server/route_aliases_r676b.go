package httpserver

// (#676 R60) route-drift family part 2: real PATCH toggle + correlation
// rule DELETE, mirroring the collection handlers' ownership semantics.

import (
	"encoding/json"
	"net/http"
)

// patchAnomalyRule implements PATCH /api/v1/audit/rules/{id} (console
// enable/disable) with the same ownership posture as the collection DELETE.
func (s *HTTPServer) patchAnomalyRule(w http.ResponseWriter, r *http.Request, idStr string) {
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	// (#826 R48) tenant context alone authorized mutations - any
	// authenticated member could blind the detector / delete alert
	// rules / inject block_ip enforcement. Admin scope now required
	// (#815/#818 canon; the audit package never received it).
	if !isPlatform && !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeJSONError(w, http.StatusBadRequest, `body must be {"enabled": true|false}`)
		return
	}
	// DB-first (mirrors #502 R290 posture), in-memory fallback.
	if s.memMapRepo2 != nil {
		rule, gerr := s.memMapRepo2.GetJSON(r.Context(), "audit_anomaly_rules", idStr)
		if gerr != nil || rule == nil {
			writeJSONError(w, http.StatusNotFound, "rule not found")
			return
		}
		rt, _ := rule["tenant_id"].(string)
		if rt == "" || !(rt == callerTenant || isPlatform) {
			writeJSONError(w, http.StatusNotFound, "rule not found")
			return
		}
		rule["enabled"] = *req.Enabled
		if serr := s.memMapRepo2.StoreJSON(r.Context(), "audit_anomaly_rules", idStr, rule); serr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to update rule")
			return
		}
		writeJSON(w, http.StatusOK, rule)
		return
	}
	anomalyRulesMu.Lock()
	defer anomalyRulesMu.Unlock()
	for i, rule := range anomalyRules {
		if rule["id"] == idStr {
			rt, _ := rule["tenant_id"].(string)
			if rt == "" || !(rt == callerTenant || isPlatform) {
				break
			}
			rule["enabled"] = *req.Enabled
			anomalyRules[i] = rule
			writeJSON(w, http.StatusOK, rule)
			return
		}
	}
	writeJSONError(w, http.StatusNotFound, "rule not found")
}

// handleCorrelationRuleByID: DELETE /api/v1/audit/correlation/rules/{id} -
// real deletion on the rule set with the GET filter's tenant semantics.
func (s *HTTPServer) handleCorrelationRuleByID(w http.ResponseWriter, r *http.Request, idStr string) {
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	// (#826 R48) tenant context alone authorized mutations - any
	// authenticated member could blind the detector / delete alert
	// rules / inject block_ip enforcement. Admin scope now required
	// (#815/#818 canon; the audit package never received it).
	if !isPlatform && !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	corrRuleMu.Lock()
	found := false
	kept := corrRules[:0]
	for _, rl := range corrRules {
		if rl.ID == idStr && rl.TenantID != "" && (rl.TenantID == callerTenant || isPlatform) {
			found = true
			continue
		}
		kept = append(kept, rl)
	}
	corrRules = kept
	corrRuleMu.Unlock()
	if !found {
		writeJSONError(w, http.StatusNotFound, "rule not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
