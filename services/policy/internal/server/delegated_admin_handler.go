package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	ggidrbac "github.com/ggid/ggid/pkg/rbac"
	"github.com/google/uuid"
)

type DelegatedAdmin struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Delegator   string    `json:"delegator"`
	Delegate    string    `json:"delegate"`
	ScopeType   string    `json:"scope_type"`
	ScopeID     string    `json:"scope_id"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *HTTPServer) handleDelegatedAdmin(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#88 R39) SECURITY: mirror the sibling handleDelegate's admin gate
		// (delegation_handler.go:19-24) - delegated-admin creation grants
		// permissions and previously trusted the body verbatim with no
		// in-service scope check (the gateway /api/v1/policies admin prefix
		// was the only gate; direct cluster access had none).
		scopes := r.Header.Get("X-Scopes")
		if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required for delegated-admin creation")
			return
		}
		// (#88 R39) The delegator is the CALLER, never a body field - the
		// old code let anyone fabricate a delegation attributed to a
		// platform-admin UUID.
		delegator := r.Header.Get("X-User-ID")
		if delegator == "" {
			writeJSONError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		var req struct {
			TenantID    string   `json:"tenant_id"`
			Delegator   string   `json:"delegator"`
			Delegate    string   `json:"delegate"`
			ScopeType   string   `json:"scope_type"`
			ScopeID     string   `json:"scope_id"`
			Permissions []string `json:"permissions"`
			ExpiryHours int      `json:"expiry_hours"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Delegate == "" || req.ScopeType == "" {
			writeJSONError(w, http.StatusBadRequest, "delegate, scope_type required")
			return
		}
		if req.ExpiryHours <= 0 {
			req.ExpiryHours = 72
		}
		// (#88 R39) Cap the lifetime - the old code accepted 876000 (100y).
		if req.ExpiryHours > 720 {
			writeJSONError(w, http.StatusBadRequest, "expiry_hours exceeds maximum of 720 (30 days)")
			return
		}
		// (#520 R302) mirror delegation_handler (#494 R282): array cap 100
		// with per-element non-empty check - delegated_admin is the unmigrated
		// half of that fix.
		if len(req.Permissions) > 100 {
			writeJSONError(w, http.StatusBadRequest, "permissions exceeds maximum of 100")
			return
		}
		for _, p := range req.Permissions {
			if p == "" {
				writeJSONError(w, http.StatusBadRequest, "empty permission in permissions")
				return
			}
		}
		// (#546 A2 R35) registry validation: the body's permission strings were
		// bound verbatim - a tenant:admin could mint delegations carrying
		// arbitrary strings (e.g. "platform:*"). Reject keys unknown to the
		// shared SystemPermissions registry.
		if unknown := ggidrbac.ValidatePermissionKeys(req.Permissions); len(unknown) > 0 {
			writeJSONError(w, http.StatusBadRequest,
				"unknown permission keys: "+strings.Join(unknown, ", "))
			return
		}
		now := time.Now().UTC()
		da := &DelegatedAdmin{
			ID: uuid.New().String(), TenantID: callerTenant(r),
			Delegator: delegator, Delegate: req.Delegate,
			ScopeType: req.ScopeType, ScopeID: req.ScopeID,
			Permissions: req.Permissions,
			ExpiresAt:   now.Add(time.Duration(req.ExpiryHours) * time.Hour),
			CreatedAt:   now,
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_delegated_admins", da.ID, map[string]any{
				"tenant_id": da.TenantID, "delegator": da.Delegator, "delegate": da.Delegate,
				"scope_type": da.ScopeType, "scope_id": da.ScopeID,
				"permissions": da.Permissions, "expires_at": da.ExpiresAt,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, da)
	case http.MethodGet:
		// SECURITY (R21 P1): Filter by caller's tenant.
		tid := callerTenant(r)
		var result []map[string]any
		if s.policyMap != nil {
			rows, listErr := s.policyMap.List(r.Context(), "policy_delegated_admins")
			if listErr != nil {
				writeJSONError(w, http.StatusInternalServerError, "policy store unavailable") // #468 R262
				return
			}
			for _, row := range rows {
				if pmGetString(row, "tenant_id") == tid {
					result = append(result, row)
				}
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"delegations": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
