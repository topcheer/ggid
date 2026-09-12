package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type PermissionBoundary struct {
	ID            string    `json:"id"`
	Role          string    `json:"role"`
	MaxScopes     []string  `json:"max_scopes"`
	DeniedActions []string  `json:"denied_actions"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (s *HTTPServer) handlePermissionBoundaries(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		// (#546 R315) SECURITY: mirror the sibling delegated-admin gate
		// (#88 R39) - a permission boundary caps a role's max_scopes and
		// denies actions, i.e. authorization-shaping config; it previously
		// trusted the body verbatim with no in-service scope check (the
		// gateway /api/v1/policies admin prefix was the only gate; direct
		// cluster access had none).
		scopes := r.Header.Get("X-Scopes")
		if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required for permission-boundary configuration")
			return
		}
		var req struct {
			Role          string   `json:"role"`
			MaxScopes     []string `json:"max_scopes"`
			DeniedActions []string `json:"denied_actions"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Role == "" {
			writeJSONError(w, http.StatusBadRequest, "role required")
			return
		}
		pb := &PermissionBoundary{
			ID: "pb-" + uuid.New().String()[:8], Role: req.Role,
			MaxScopes: req.MaxScopes, DeniedActions: req.DeniedActions,
			UpdatedAt: time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_permission_boundaries", req.Role, map[string]any{
				"id": pb.ID, "role": pb.Role, "max_scopes": pb.MaxScopes,
				"denied_actions": pb.DeniedActions, "updated_at": pb.UpdatedAt,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "configured", "boundary": pb})
	case http.MethodGet:
		// (#546 R315) boundaries are authorization-shaping security config;
		// the list-all read is admin-gated like the mutation arm.
		scopes := r.Header.Get("X-Scopes")
		if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required for permission-boundary configuration")
			return
		}
		var result []map[string]any
		if s.policyMap != nil {
			rows, listErr := s.policyMap.List(r.Context(), "policy_permission_boundaries")
			if listErr != nil {
				writeJSONError(w, http.StatusInternalServerError, "policy store unavailable") // #468 R262
				return
			}
			result = rows
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"boundaries": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
