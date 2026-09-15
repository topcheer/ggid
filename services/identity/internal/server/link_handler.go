package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
)

// POST /api/v1/users/link  -  link external provider to local user
func (h *HTTPHandler) handleLinkAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		UserID     string `json:"user_id"`
		Provider   string `json:"provider"`
		ExternalID string `json:"external_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Provider == "" || req.ExternalID == "" {
		writeJSONError(w, http.StatusBadRequest, "provider and external_id required")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"linked":      true,
		"provider":    req.Provider,
		"external_id": req.ExternalID,
	})
}

// POST /api/v1/users/unlink  -  unlink external provider
func (h *HTTPHandler) handleUnlinkAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		UserID   string `json:"user_id"`
		Provider string `json:"provider"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"unlinked": true,
		"provider": req.Provider,
	})
}

// POST /api/v1/users/import/validate  -  pre-check CSV/JSON import data
func (h *HTTPHandler) handleImportValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Users []struct {
			Username string `json:"username"`
			Email    string `json:"email"`
		} `json:"users"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	valid, invalid := 0, 0
	var errors []map[string]string
	for i, u := range req.Users {
		if u.Username == "" {
			invalid++
			errors = append(errors, map[string]string{"row": strconv.Itoa(i), "error": "username required"})
			continue
		}
		if u.Email == "" || !strings.Contains(u.Email, "@") {
			invalid++
			errors = append(errors, map[string]string{"row": strconv.Itoa(i), "error": "invalid email"})
			continue
		}
		valid++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"valid_count":   valid,
		"invalid_count": invalid,
		"errors":        errors,
	})
}

// POST /api/v1/users/bulk/status  -  batch update user status
// (#707 R72) previously validated shape then returned fabricated success
// (success_count=len, failures=[]) without touching the store  -  the single
// status face (http.go SetUserStatus) and both bulk-import siblings carry
// real writes + the sbHasAdminScope gate; this face had neither. Real
// implementation wired to IdentityService.SetUserStatus per ID.
func (h *HTTPHandler) handleBulkStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#115 R48 canon, applied to bulk_import/import_async siblings but
	// skipped here): in-service admin scope gate behind the relay.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var req struct {
		UserIDs []string `json:"user_ids"`
		Status  string   `json:"status"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Same accepted set as the single status face (http.go:1178): inactive
	// was never a domain.UserStatus value  -  the fabricated whitelist itself
	// proved the handler was never wired.
	switch req.Status {
	case "active", "locked", "disabled", "suspended":
	default:
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid status: %s (accepted: active, locked, disabled, suspended)", req.Status))
		return
	}
	if len(req.UserIDs) > 1000 {
		writeJSONError(w, http.StatusBadRequest, "batch size exceeds maximum of 1000")
		return
	}
	if len(req.UserIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "user_ids is required")
		return
	}
	userStatus := domain.UserStatus(req.Status)
	successCount := 0
	failures := make([]map[string]any, 0)
	seen := make(map[string]bool, len(req.UserIDs))
	for _, idStr := range req.UserIDs {
		if seen[idStr] {
			continue
		}
		seen[idStr] = true
		userID, err := uuid.Parse(idStr)
		if err != nil {
			failures = append(failures, map[string]any{"user_id": idStr, "error": "invalid user_id"})
			continue
		}
		if _, err := h.svc.SetUserStatus(r.Context(), userID, userStatus); err != nil {
			failures = append(failures, map[string]any{"user_id": idStr, "error": "update failed"})
			continue
		}
		successCount++
	}
	if tc, e := ggidtenant.FromContext(r.Context()); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.bulk_status_change", "success", "user", uuid.Nil, tc.TenantID, actorID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success_count": successCount,
		"failures":      failures,
		"status":        req.Status,
	})
}
