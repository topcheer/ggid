package server

import (
	"encoding/json"
	"net/http"
)

// POST /api/v1/users/provision-webhook — receive external IdP provisioning events
//
// (#53 R65) STATUS: NOT IMPLEMENTED. The switch below used to fabricate a
// 200 {"provisioning_status":"processed"} receipt without a single side
// effect (the "Would call h.svc.CreateUser" TODO never landed) - an IdP
// pushing a deprovision event got a success receipt while the user kept
// every credential. Until real provisioning persistence lands (see #53
// vanishing-mutating-stubs family), fail honestly with 501 so callers can
// retry/alert instead of trusting a fabricated receipt (#967 canon).
func (h *HTTPHandler) handleProvisionWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#479 R269) provisioning control-plane receiver had ZERO auth: any
	// east-west caller could submit IdP create/update/delete user events.
	// Gate platform-only (cross-tenant user lifecycle, zero tenant
	// attribution in the event payload - #458 discipline).
	if !hasPlatformAdminScope(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	var req struct {
		EventType  string         `json:"event_type"`
		SourceIDP  string         `json:"source_idp"`
		ExternalID string         `json:"external_id"`
		Email      string         `json:"email"`
		Username   string         `json:"username"`
		FirstName  string         `json:"first_name"`
		LastName   string         `json:"last_name"`
		Attributes map[string]any `json:"attributes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	if req.EventType == "" || req.ExternalID == "" {
		writeJSONError(w, http.StatusBadRequest, "event_type and external_id required")
		return
	}

	// (#53 R65) No persistence wired: acknowledge honestly instead of
	// fabricating a processed receipt (was: unconditional 200 "processed"
	// with a per-event-type success message and zero writes).
	writeJSONError(w, http.StatusNotImplemented,
		"provision-webhook receiver is not implemented: events are not persisted or acted on; do not rely on this endpoint (see issue #53)")
}
