package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// POST /api/v1/users/{id}/merge — merge source user into target user.
// Body: {"source_user_id": "...", "reason": "..."}
// Migrates: linked accounts, sessions, audit records, memberships.
// Source user is deactivated after successful merge.
func (h *HTTPHandler) handleMerge(ctx context.Context, targetUserID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#53 family, R77 round) honest 501: this handler used to execute only
	// DeactivateUser(source) and then fabricate a 5-step "completed" report
	// claiming linked accounts/sessions/audit records/memberships had been
	// migrated ("reassigned via DB foreign key update", "sessions
	// transferred", ...) with zero migration code behind it. A silent
	// deactivation-only half-success presented as a completed merge is worse
	// than an honest refusal, so the whole endpoint now answers 501 per the
	// org_transfer precedent (org_transfer_handler.go) until a real
	// cross-service migration engine exists.
	writeJSONError(w, http.StatusNotImplemented, "user merge is not implemented: account migration engine does not exist (see issue #53)")
}
