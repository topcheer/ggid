package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ggid/ggid/pkg/hierarchy"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
)

// handlePasswordPolicyConfig handles GET/PUT /api/v1/providers/config?key=password_policy
// This extends the provider config API to support password policy via the
// same hierarchical config system.
//
// GET returns the resolved policy (app→tenant→instance→default)
// PUT saves at the specified scope

func (h *Handler) handlePasswordPolicyConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY (#247 R99): ALL policy writes are admin-gated, before any DB
	// dependency - the #158 instance fix left the tenant-scope path open to
	// any tenant user weakening their tenant's whole password policy.
	if r.Method == http.MethodPut && !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required to modify password policy")
		return
	}
	pool := h.getPool()
	if pool == nil && r.Method != http.MethodPut {
		writeError(w, http.StatusServiceUnavailable, "database not configured")
		return
	}
	// (R485 sa-59 F4) for PUT the pool check runs AFTER authorization: a
	// tenant:admin escalation attempt must get 403, not a 503 that hides
	// whether the scope gate would have fired.

	// SECURITY: Only allow operating on the caller's own tenant (from gateway JWT).
	callerTenant := r.Header.Get("X-Tenant-ID")
	if callerTenant == "" {
		writeError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if _, err := uuid.Parse(callerTenant); err != nil {
		writeError(w, http.StatusBadRequest, "invalid tenant context")
		return
	}

	switch r.Method {
	case http.MethodGet:
		// SECURITY: Override tenant_id query param with caller's tenant.
		queryTID := r.URL.Query().Get("tenant_id")
		if queryTID != "" && queryTID != callerTenant {
			if !hasAdminScope(r) {
				writeError(w, http.StatusForbidden, "cannot access other tenants' password policy")
				return
			}
		}
		var tenantID *uuid.UUID
		if tid := r.URL.Query().Get("tenant_id"); tid != "" {
			if parsed, err := uuid.Parse(tid); err == nil {
				tenantID = &parsed
			}
		}
		var clientID *string
		if cid := r.URL.Query().Get("client_id"); cid != "" {
			clientID = &cid
		}

		// Default from code
		defaultCfg := service.PasswordPolicyConfig{
			MinLength:    12,
			MaxLength:    64,
			RequireUpper: true,
			RequireLower: true,
			RequireDigit: true,
		}

		cfg := service.GetPasswordPolicyHierarchical(r.Context(), pool, tenantID, clientID, defaultCfg)

		// Check source. (R482 sa-51 F2) the error was previously discarded
		// (`_`): during a DB outage GET answered "source":"default" even
		// when the tenant/instance had a configured policy, misleading
		// admins into PUT-ing a new one. Distinguish degraded from absent.
		source := "default"
		resolved, srcErr := hierarchy.GetConfig(r.Context(), pool, "password_policy", tenantID, clientID, nil)
		switch {
		case srcErr == nil && resolved != nil:
			source = resolved.Source
		case srcErr != nil && !errors.Is(srcErr, hierarchy.ErrNoConfig):
			source = "unavailable"
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"policy": cfg,
			"source": source,
		})

	case http.MethodPut:
		var body struct {
			Scope    string                       `json:"scope"`
			TenantID string                       `json:"tenant_id"`
			ClientID string                       `json:"client_id"`
			Policy   service.PasswordPolicyConfig `json:"policy"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}

		scope := hierarchy.ScopeType(body.Scope)
		if scope == "" {
			scope = hierarchy.ScopeInstance
		}

		// (R485 sa-59 F4) instance/app rows resolve for EVERY tenant
		// (hierarchy step 3) - writing them is a platform action. A
		// tenant:admin PUT with the scope field omitted used to default to
		// instance scope and weaken the global policy from inside one
		// tenant.
		if scope != hierarchy.ScopeTenant && !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "instance/app scope requires platform:admin")
			return
		}

		var tenantID *uuid.UUID
		if body.TenantID != "" {
			// SECURITY: Verify caller's tenant matches requested tenant.
			// (R485 sa-59 F4) cross-tenant writes are platform-level: a
			// foreign tenant:admin used to pass via hasAdminScope.
			if body.TenantID != callerTenant {
				if !hasPlatformAdminScope(r) {
					writeError(w, http.StatusForbidden, "cannot modify other tenants' password policy")
					return
				}
			}
			if parsed, err := uuid.Parse(body.TenantID); err == nil {
				tenantID = &parsed
			}
		}
		var clientID *string
		if body.ClientID != "" {
			clientID = &body.ClientID
		}

		// Validate scope consistency
		if scope == hierarchy.ScopeTenant && tenantID == nil {
			writeError(w, http.StatusBadRequest, "tenant_id required for tenant scope")
			return
		}
		if scope == hierarchy.ScopeApp && (tenantID == nil || clientID == nil) {
			writeError(w, http.StatusBadRequest, "tenant_id and client_id required for app scope")
			return
		}

		// (#158 R64) the PUT used to accept any numeric policy - a typo'd
		// min_length of 0 (or negative) was stored and echoed back while
		// silently disabling password complexity. Bound it now; collapsing
		// the three policy sources (static YAML / provider_configs /
		// identity's nonexistent password_policies table) is tracked on the
		// issue.
		if body.Policy.MinLength < 1 || body.Policy.MinLength > 128 {
			writeError(w, http.StatusBadRequest, "policy min_length must be between 1 and 128")
			return
		}

		if pool == nil {
			writeError(w, http.StatusServiceUnavailable, "database not configured")
			return
		}
		if err := service.SetPasswordPolicyHierarchical(r.Context(), pool, scope, tenantID, clientID, body.Policy); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save policy")
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status": "saved",
			"scope":  scope,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
