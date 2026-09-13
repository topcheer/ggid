package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

type ResourceACL struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	ResourcePath  string    `json:"resource_path"`
	Principal     string    `json:"principal"`
	PrincipalType string    `json:"principal_type"`
	Effect        string    `json:"effect"`
	Priority      int       `json:"priority"`
	CreatedAt     time.Time `json:"created_at"`
}

func (s *HTTPServer) handleResourceACL(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#589 R30) sibling write paths all gate (http.go:249/:494);
		// this minted persistent allow-ACLs for any authenticated member.
		if !hasAdminScopeAny(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			TenantID      string `json:"tenant_id"`
			ResourcePath  string `json:"resource_path"`
			Principal     string `json:"principal"`
			PrincipalType string `json:"principal_type"`
			Effect        string `json:"effect"`
			Priority      int    `json:"priority"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.ResourcePath == "" || req.Principal == "" {
			writeJSONError(w, http.StatusBadRequest, "resource_path and principal required")
			return
		}
		// (#483(D) R275) Priority persisted verbatim - bound like geofencing.
		if req.Priority < 0 || req.Priority > 1000 {
			writeJSONError(w, http.StatusBadRequest, "priority must be between 0 and 1000")
			return
		}
		if req.Effect == "" {
			req.Effect = "allow"
		}
		if req.PrincipalType == "" {
			req.PrincipalType = "user"
		}
		acl := &ResourceACL{
			ID: uuid.New().String(), TenantID: callerTenant(r), ResourcePath: req.ResourcePath,
			Principal: req.Principal, PrincipalType: req.PrincipalType, Effect: req.Effect,
			Priority: req.Priority, CreatedAt: time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_resource_acls", acl.ID, map[string]any{
				"tenant_id": acl.TenantID, "resource_path": acl.ResourcePath,
				"principal": acl.Principal, "principal_type": acl.PrincipalType,
				"effect": acl.Effect, "priority": acl.Priority,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, acl)
	case http.MethodGet:
		resource := r.URL.Query().Get("resource")
		tid := r.Header.Get("X-Tenant-ID")
		var result []*ResourceACL
		if s.policyMap != nil {
			rows, listErr := s.policyMap.List(r.Context(), "policy_resource_acls")
			if listErr != nil {
				// (#468 R262) mirror the write path's 503 stance - an
				// outage is not an empty ACL table.
				writeJSONError(w, http.StatusInternalServerError, "policy store unavailable")
				return
			}
			for _, row := range rows {
				if pmGetString(row, "tenant_id") != tid {
					continue
				}
				acl := &ResourceACL{
					ID: pmGetString(row, "id"), TenantID: pmGetString(row, "tenant_id"),
					ResourcePath: pmGetString(row, "resource_path"), Principal: pmGetString(row, "principal"),
					PrincipalType: pmGetString(row, "principal_type"), Effect: pmGetString(row, "effect"),
				}
				if resource != "" && !pathMatch(acl.ResourcePath, resource) {
					continue
				}
				result = append(result, acl)
			}
		}
		if result == nil {
			result = []*ResourceACL{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"acls": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func pathMatch(pattern, path string) bool {
	if strings.HasSuffix(pattern, "/*") {
		return strings.HasPrefix(path, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == path
}
