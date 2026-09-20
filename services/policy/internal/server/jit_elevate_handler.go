package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/google/uuid"
)

// POST /api/v1/policies/jit/elevate — request just-in-time privilege elevation.
// SECURITY: Always requires approval — no-approval mode is dangerous and disabled.
func (s *HTTPServer) handleJITElevate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: require tenant context.
	tid, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	// (#955 R57) #948 canon: request-header strings parse fail-closed.
	// MustParse turned any non-UUID X-Tenant-ID into a panic (stable 500
	// per request on the direct-connect surface).
	tenantID, err := uuid.Parse(tid)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid X-Tenant-ID header")
		return
	}

	// SECURITY: require authenticated user.
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusForbidden, "authentication required")
		return
	}
	userID, uerr := uuid.Parse(userIDStr)
	if uerr != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid X-User-ID header")
		return
	}

	var req struct {
		UserID           string `json:"user_id"`
		RequestedRole    string `json:"requested_role"`
		Duration         string `json:"duration"`
		Justification    string `json:"justification"`
		ApprovalRequired bool   `json:"approval_required"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.RequestedRole == "" {
		writeJSONError(w, http.StatusBadRequest, "requested_role required")
		return
	}

	// SECURITY: Use the authenticated caller's user ID, not a body-supplied one.
	req.UserID = userID.String()

	// (#497 R285) parse error was discarded - garbage duration ("2 h",
	// "45min") silently became the 4h default: a stored grant that differs
	// from requester intent with no failure signal. Honest 400.
	dur, derr := time.ParseDuration(req.Duration)
	if derr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "duration must be a Go duration string (e.g. 90m, 2h)"})
		return
	}
	if dur < 0 {
		// (#513 R298) mirror the request-path clamp (jit_handler.go:99):
		// negative durations passed all three gates below and reached the
		// approve side (which does not revalidate) as an already-expired
		// ACTIVE grant.
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "duration must be positive"})
		return
	}
	if dur == 0 {
		dur = 4 * time.Hour
	}
	// Cap duration to prevent excessive elevation windows.
	if dur > 8*time.Hour {
		dur = 8 * time.Hour
	}
	expiresAt := time.Now().UTC().Add(dur)

	// SECURITY: Always require approval — no-approval mode bypasses PAM controls.
	// Create a pending JIT request in the database.
	jitReq := &repository.JITRequest{
		ID:          uuid.New(),
		TenantID:    tenantID,
		UserID:      userID,
		Reason:      req.RequestedRole + ": " + req.Justification,
		DurationMin: int(dur.Minutes()),
		Status:      "pending",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	// (#808 R36) nil store used to skip persistence yet still return 202
	// pending_approval with a request_id that no approval flow can ever
	// find (fabricated acceptance). Honest 503: the server is not wired to
	// a JIT store, so elevation cannot be requested here.
	if s.jitRepo == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "JIT store not configured; elevation requests are not accepted")
		return
	}
	if err := s.jitRepo.Create(r.Context(), jitReq); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create JIT request")
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":         "pending_approval",
		"request_id":     jitReq.ID.String(),
		"requested_role": req.RequestedRole,
		"duration":       dur.String(),
		"justification":  req.Justification,
		"expires_at":     expiresAt.Format(time.RFC3339),
	})
}
