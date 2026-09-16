package server

import (
	"log/slog"
	"net/http"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handleLoginAttemptsReset clears brute force counters for a specific user.
// DELETE /api/v1/auth/login-attempts/:username
//
// Admin-only endpoint. Clears Redis lockout key so the user can immediately
// retry login without waiting for the lockout window to expire.
func (h *Handler) handleLoginAttemptsReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY (#243 R97): the 'Admin-only' comment above was never enforced
	// - any authenticated user could clear any user's brute-force lockout
	// counter, defeating account lockout. Mirror session_revoke_handler's
	// admin gate.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// Extract username from path.
	username := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/login-attempts/")
	if username == "" || strings.Contains(username, "/") {
		writeError(w, http.StatusBadRequest, "username required in path")
		return
	}
	// (#243 R97) charset+length cap: username feeds a Redis key verbatim -
	// '*' would batch-delete via the SCAN variant, ':' would shift the key
	// namespace.
	if len(username) > 64 || !validUsernameChars(username) {
		writeError(w, http.StatusBadRequest, "invalid username")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid X-Tenant-ID header required")
		return
	}

	// Audit the admin action (declared before use - the failure branch below
	// audits "failure" and must not reference a later variable).
	adminID, _ := uuid.Parse(r.Header.Get("X-User-ID"))

	// Reset failed login counter in Redis.
	if err := h.authSvc.ResetFailedLogins(r.Context(), tc.TenantID, username); err != nil {
		// (#788 E3 R33) the error was previously discarded: 200 "cleared" +
		// an unconditional audit "success" while the counter was NOT reset.
		slog.Error("login-attempts reset failed", "error", err, "username", username)
		h.publishAuditEvent("auth.login_attempts.reset", "failure", tc.TenantID, adminID)
		writeError(w, http.StatusInternalServerError, "failed to reset login attempts")
		return
	}
	h.publishAuditEvent("auth.login_attempts.reset", "success", tc.TenantID, adminID)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "cleared",
		"username": username,
		"message":  "Login attempt counter reset. User can retry immediately.",
	})
}

// validUsernameChars enforces [A-Za-z0-9._-] so usernames cannot carry Redis
// key metacharacters (#243 R97).
func validUsernameChars(u string) bool {
	for _, c := range u {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
