package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// DeprovisionUser orchestrates a full user deprovisioning workflow:
// the ONLY step that actually executes is deactivation (status ->
// disabled). Everything else is reported honestly as not performed.
//
// POST /api/v1/users/{id}/deprovision
func (h *HTTPHandler) handleDeprovision(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason      string `json:"reason"`
		ExportAudit bool   `json:"export_audit"`
	}
	// Body is optional
	if r.ContentLength > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}

	// 1. Get user info first (for audit export)
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "user not found")
		return
	}

	// 2. Deactivate the user (status -> disabled, blocks login).
	// (#53 R104, sa-137/138) a deactivation failure previously appended a
	// "failed" step and STILL returned 200 {status:"deprovisioned"}.
	_, err = h.svc.DeactivateUser(ctx, userID)
	if err != nil {
		// (R185 sa-120/sa-121) err.Error() inlines the raw pgx cause
		// (host/user/dbname via the pkg/errors 'code: message: %v' format)
		// into an admin-reachable 500 body - and this body was the ONLY
		// error record server-side, so the slog line is not optional.
		slog.Error("deprovision: deactivate failed", "user_id", userID.String(), "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "failed",
			"user_id": userID.String(),
			"steps": []map[string]any{{
				"step": "deactivate", "status": "failed", "error": "deactivation failed",
			}},
		})
		return
	}
	steps := []map[string]any{{
		"step": "deactivate", "status": "completed", "new_status": "disabled",
	}}

	// 3-5. (#53 R104) The previous response hardcoded revoke_memberships /
	// disable_mfa / revoke_sessions as "completed" with fabricated notes
	// ("cascading membership removal via DB RLS" - RLS isolates reads, it
	// does not cascade deletes; "auth service invalidates tokens on next
	// verify" - JWT verification and introspection never query user status,
	// only the login path does). Nothing performs these revocations, so
	// they are reported as not performed instead of fabricated.
	steps = append(steps,
		map[string]any{"step": "revoke_memberships", "status": "not_performed",
			"note": "no cascade removes memberships on deactivation; revoke manually"},
		map[string]any{"step": "disable_mfa", "status": "not_performed",
			"note": "MFA factors remain stored; they only fail after login is blocked"},
		map[string]any{"step": "revoke_sessions", "status": "not_performed",
			"note": "existing access/refresh tokens stay valid until natural expiry - revoke sessions/tokens manually"},
	)

	// 6. Export audit (optional) - previously reported "completed" without
	// calling the audit service; it is a pointer for the admin, not a result.
	var auditExport map[string]any
	if req.ExportAudit {
		auditExport = map[string]any{
			"user_id":     userID.String(),
			"username":    user.Username,
			"email":       user.Email,
			"exported_at": time.Now().UTC().Format(time.RFC3339),
			"note":        "audit trail available via audit service /api/v1/audit/export (not exported here)",
		}
		steps = append(steps, map[string]any{
			"step": "export_audit", "status": "not_performed",
		})
	}

	successCount := 0
	for _, s := range steps {
		if s["status"] == "completed" {
			successCount++
		}
	}

	response := map[string]any{
		"status":           "deactivated",
		"user_id":          userID.String(),
		"username":         user.Username,
		"reason":           req.Reason,
		"steps":            steps,
		"completed":        successCount,
		"total_steps":      len(steps),
		"deprovisioned_at": time.Now().UTC().Format(time.RFC3339),
	}
	if auditExport != nil {
		response["audit_export"] = auditExport
	}

	writeJSON(w, http.StatusOK, response)
}
