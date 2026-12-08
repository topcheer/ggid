package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// GET /api/v1/users/{id}/management-chain
func (h *HTTPHandler) handleManagementChain(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#53 cluster, sa-125 landed R55) previously returned a hardcoded
	// fabricated chain INCLUDING next_approver/escalation_path routing
	// metadata - approval flows wired to it would route to nonexistent
	// users while silently succeeding. Fail honestly until a real
	// management-chain source exists.
	writeJSONError(w, http.StatusNotImplemented, "management-chain is not implemented")
}
