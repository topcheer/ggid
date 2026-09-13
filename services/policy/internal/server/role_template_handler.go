package httpserver

import (
	"encoding/json"
	"net/http"
)

var roleTemplates = map[string][]string{
	"admin":    {"users:read", "users:write", "roles:read", "roles:write", "policies:read", "policies:write", "audit:read"},
	"operator": {"users:read", "users:write", "roles:read", "policies:read"},
	"viewer":   {"users:read", "roles:read", "policies:read", "audit:read"},
	"auditor":  {"users:read", "audit:read", "policies:read"},
}

func (s *HTTPServer) handleRoleTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": roleTemplates})
}

// (#600 R34) apply is a security-control-shaped MUTATION endpoint that had
// zero gates (no admin scope, no tenant header) while every sibling
// mutation in the same mux is double-gated (handleRoleByID http.go:249
// family), AND it fabricated {"created":true} with no persistence - the
// lying-contract class deleted from auth in 3fcf9eb15. No role store is
// wired here yet, so per the 501-canon (real path absent -> honest 501,
// never fake success) the endpoint is gated and then fails honestly.
func (s *HTTPServer) handleRoleTemplateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// Gate 1: admin scope (same single-source check as sibling mutations).
	if !hasAdminScopeAny(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin scope required"})
		return
	}
	// Gate 2: tenant context (fail-closed, mirrors handleRoleByID).
	if r.Header.Get("X-Tenant-ID") == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant context required"})
		return
	}
	var req struct {
		Template string `json:"template"`
		RoleName string `json:"role_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	perms, ok := roleTemplates[req.Template]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown template"})
		return
	}
	// Honest contract: no persistence exists. The template expansion is
	// returned as a PREVIEW, never as a created role.
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error":       "role template apply is not implemented; no role was created",
		"template":    req.Template,
		"role_name":   req.RoleName,
		"permissions": perms,
		"created":     false,
	})
}
