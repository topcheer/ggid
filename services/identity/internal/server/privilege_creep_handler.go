package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handlePrivilegeCreep routes privilege creep API requests.
// GET  /api/v1/identity/privilege-creep/alerts        list alerts
// GET  /api/v1/identity/privilege-creep/diff/:user_id  user diff
// POST /api/v1/identity/privilege-creep/scan          trigger scan
func (h *HTTPHandler) handlePrivilegeCreep(w http.ResponseWriter, r *http.Request) {
	// (#869 R68, sa-264 gap) the scan leg was left ungated by the first
	// commit - same in-service-only gate as the baseline sibling.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/identity/privilege-creep")
	path = strings.TrimPrefix(path, "/")

	if path == "" || path == "alerts" {
		if r.Method == http.MethodGet {
			h.pcListAlerts(w, r)
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if path == "scan" {
		if r.Method == http.MethodPost {
			h.pcTriggerScan(w, r)
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if strings.HasPrefix(path, "diff/") {
		if r.Method == http.MethodGet {
			h.pcUserDiff(w, r, strings.TrimPrefix(path, "diff/"))
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	writeJSONError(w, http.StatusNotFound, "not found")
}

func (h *HTTPHandler) pcListAlerts(w http.ResponseWriter, r *http.Request) {
	if h.pcRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": []any{}, "count": 0})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	alerts, err := h.pcRepo.ListAlerts(r.Context(), tc.TenantID)
	if err != nil {
		slog.Error("privilege creep alerts list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to list alerts")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"alerts": alerts,
		"count":  len(alerts),
	})
}

func (h *HTTPHandler) pcUserDiff(w http.ResponseWriter, r *http.Request, userIDStr string) {
	if h.pcRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": []any{}, "count": 0})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	if _, err := uuid.Parse(userIDStr); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// In a full implementation, fetch user's actual permissions and roles
	// from the identity service. For now, return a placeholder diff.
	// The ComputeDiff function is the core logic, callable with real data.
	roles := r.URL.Query()["role"]
	expected := r.URL.Query()["expected"]
	actual := r.URL.Query()["actual"]

	if len(roles) == 0 && len(expected) == 0 && len(actual) == 0 {
		// No query params: return empty diff for this user.
		writeJSON(w, http.StatusOK, &PrivilegeDiff{
			UserID: userIDStr,
		})
		return
	}

	diff := ComputeDiff(userIDStr, roles, expected, actual)
	_ = tc // tenant resolved for future DB-backed diff
	writeJSON(w, http.StatusOK, diff)
}

func (h *HTTPHandler) pcTriggerScan(w http.ResponseWriter, r *http.Request) {
	if h.pcRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": []any{}, "count": 0})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	// In production: fetch all users, their roles, and effective permissions
	// from the identity service, then run the scan.
	// For manual trigger, accept a JSON body with the data for testing.
	var req struct {
		UserPermissions map[string][]string `json:"user_permissions"`
		UserRoles       map[string][]string `json:"user_roles"`
		ActiveUserIDs   []string            `json:"active_user_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		// (#901 R36) MaxBytesReader overflow is a size rejection, not a
		// parse error - classify as 413 (gateway router.go:426 canon).
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		// (#900 R35, #664 R56 canon) malformed JSON must be an honest 400,
		// not a silent-success "no users to scan" - operators believed the
		// scan ran while the payload was discarded. An empty body (io.EOF)
		// remains the legitimate no-op trigger.
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if len(req.ActiveUserIDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "completed",
			"alerts":  0,
			"message": "no users to scan",
		})
		return
	}

	count, err := h.pcRepo.RunScan(r.Context(), tc.TenantID, req.UserPermissions, req.UserRoles, req.ActiveUserIDs)
	if err != nil {
		slog.Error("privilege creep scan failed", "error", err) // (#R199 V1 sa-175 gap)
		writeJSONError(w, http.StatusInternalServerError, "scan failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "completed",
		"alerts":        count,
		"users_scanned": len(req.ActiveUserIDs),
	})
}

// handlePrivilegeBaseline sets role permission baselines.
// PUT /api/v1/policy/roles/:id/baseline
func (h *HTTPHandler) handlePrivilegeBaseline(w http.ResponseWriter, r *http.Request) {
	// (#869 R68) this route is NOT under the gateway's /api/v1/admin/ gate -
	// the in-service check is the ONLY gate. X-Tenant-ID is caller-controlled
	// and was the sole input, so any tenant user could rewrite baselines.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPut {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.pcRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": []any{}, "count": 0})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	// Extract role_id from path: /api/v1/policy/roles/:id/baseline
	roleID := extractRoleIDFromPath(r.URL.Path)
	if roleID == "" {
		writeJSONError(w, http.StatusBadRequest, "role_id required in path")
		return
	}

	var req struct {
		StandardPermissions []string `json:"standard_permissions"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.StandardPermissions) == 0 {
		writeJSONError(w, http.StatusBadRequest, "standard_permissions required")
		return
	}

	baseline := &PrivilegeBaseline{
		RoleID:              roleID,
		TenantID:            tc.TenantID.String(),
		StandardPermissions: req.StandardPermissions,
	}
	if err := h.pcRepo.SetBaseline(r.Context(), baseline); err != nil {
		slog.Error("privilege creep baseline set failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to set baseline")
		return
	}
	writeJSON(w, http.StatusOK, baseline)
}

// extractRoleIDFromPath parses /api/v1/policy/roles/:id/baseline → :id
func extractRoleIDFromPath(path string) string {
	if !strings.Contains(path, "/baseline") {
		return ""
	}
	segments := strings.Split(path, "/")
	for i, s := range segments {
		if s == "roles" && i+1 < len(segments) {
			return segments[i+1]
		}
	}
	return ""
}
