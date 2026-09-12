package server

import (
	"encoding/json"
	"net/http"
	"time"
)

// POST /api/v1/auth/risk-notify
func (h *Handler) handleRiskNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#479 R269) security-event notify for an ARBITRARY user_id had zero
	// auth - sibling breach-notify got an admin gate in R9, this arm was
	// missed. Platform-only: cross-user trigger, zero tenant attribution
	// (#458 discipline).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	var req struct {
		UserID    string `json:"user_id"`
		EventType string `json:"event_type"` // new_device, impossible_travel, brute_force
		Channel   string `json:"channel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.UserID == "" || req.EventType == "" {
		writeError(w, http.StatusBadRequest, "user_id and event_type required")
		return
	}
	channel := req.Channel
	if channel == "" {
		channel = "email"
	}
	var severity, message string
	switch req.EventType {
	case "new_device":
		severity = "medium"
		message = "New device sign-in detected"
	case "impossible_travel":
		severity = "high"
		message = "Impossible travel detected — possible account compromise"
	case "brute_force":
		severity = "critical"
		message = "Multiple failed login attempts detected"
	default:
		// (#544 V1 R313) the old default arm mapped any unknown value to
		// severity "low" + a generic message and answered 200 sent - a
		// typo'd or garbage event_type was silently accepted as a valid
		// generic notification (classification validation absent).
		writeError(w, http.StatusBadRequest, "unsupported event_type (new_device|impossible_travel|brute_force)")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "sent", "user_id": req.UserID, "event_type": req.EventType, "channel": channel, "severity": severity, "message": message, "timestamp": time.Now().UTC().Format(time.RFC3339)})
}
