package server

import (
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#53 batch-4 R234) freeze/unfreeze persisted via the real users table:
// freeze = status 'locked' (temporary, reversible - same concept the status
// endpoint maps "suspended" onto), unfreeze = 'active'. The R24/R25 501 guard
// and the in-memory store (which fabricated sessions_revoked=5) are gone.
// Declared wire semantics vs the pre-501 stub:
//   - status is persisted (was: vanished on restart);
//   - no fabricated sessions_revoked count (omitted: no real source yet -
//     wiring the NATS ggid.session.revoke publisher is a follow-up);
//   - login_blocked mirrors the stored locked status;
//   - tenant from the gateway-verified JWT context.
func (h *HTTPHandler) handleFreezeUnfreeze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		writeJSONError(w, http.StatusUnauthorized, "authentication and tenant context required")
		return
	}
	// (#447 R235 sa-97) admin-semantic lifecycle op: the handleUserByID
	// delegation runs BEFORE its adminOnlyWrite gate, so the arm enforces
	// the same predicate here (mirrors the lock/unlock arms the old dead
	// route never reached).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// path: /api/v1/users/{id}/freeze|unfreeze
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/users/"), "/")
	if len(parts) != 2 || (parts[1] != "freeze" && parts[1] != "unfreeze") {
		writeJSONError(w, http.StatusBadRequest, "user ID and action (freeze/unfreeze) are required")
		return
	}
	action := parts[1]
	userID, err := uuid.Parse(parts[0])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// Current status drives the 409 semantics and honest unfreeze gating.
	current, err := h.svc.GetUser(r.Context(), userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)

	if action == "freeze" {
		if string(current.Status) == "locked" {
			writeJSONError(w, http.StatusConflict, "user already frozen")
			return
		}
		if _, err := h.svc.SetUserStatus(r.Context(), userID, "locked"); err != nil {
			writeServiceError(w, err)
			return
		}
		h.publishAuditEvent("user.freeze", "success", "user", userID, tc.TenantID, auditActor(r))
		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":       userID,
			"status":        "frozen", // wire compat: DB stores 'locked'
			"frozen_at":     now,
			"login_blocked": true,
			"reason":        "emergency_freeze",
		})
		return
	}

	// unfreeze
	if string(current.Status) != "locked" {
		writeJSONError(w, http.StatusConflict, "user is not frozen")
		return
	}
	if _, err := h.svc.SetUserStatus(r.Context(), userID, "active"); err != nil {
		writeServiceError(w, err)
		return
	}
	h.publishAuditEvent("user.unfreeze", "success", "user", userID, tc.TenantID, auditActor(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":         userID,
		"status":          "active",
		"unfrozen_at":     now,
		"login_blocked":   false,
		"requires_reauth": true,
	})
}

// auditActor extracts the acting user from the gateway-verified header.
func auditActor(r *http.Request) uuid.UUID {
	id, _ := uuid.Parse(r.Header.Get("X-User-ID"))
	return id
}
