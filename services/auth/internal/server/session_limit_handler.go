package server

import (
	"encoding/json"
	"github.com/ggid/ggid/pkg/pii"
	"github.com/google/uuid"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type SessionLimit struct {
	UserID      string    `json:"user_id"`
	MaxSessions int       `json:"max_sessions"`
	Strategy    string    `json:"strategy"` // terminate_oldest, deny_new
	Enforced    bool      `json:"enforced"`
	UpdatedAt   time.Time `json:"updated_at"`
}

var (
	sessLimitMu sync.RWMutex
	sessLimits  = make(map[string]*SessionLimit)
)

// POST /api/v1/auth/sessions/enforce-limit
// GET /api/v1/auth/sessions/limits
func (h *Handler) handleSessionLimit(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			UserID      string `json:"user_id"`
			MaxSessions int    `json:"max_sessions"`
			Strategy    string `json:"strategy"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.UserID == "" || req.MaxSessions == 0 {
			writeError(w, http.StatusBadRequest, "user_id and max_sessions required")
			return
		}
		// (#419 R216) key was previously any non-empty string (no format
		// check, no cap, no eviction, no gate) - #417 family unbounded
		// attacker-keyed store. Require a valid UUID and an admin scope
		// (enforcing another user's session limit is admin semantics).
		if _, err := uuid.Parse(req.UserID); err != nil {
			writeError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		if !hasAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}
		if req.Strategy == "" {
			req.Strategy = "terminate_oldest"
		}
		limit := &SessionLimit{UserID: req.UserID, MaxSessions: req.MaxSessions, Strategy: req.Strategy, Enforced: true, UpdatedAt: time.Now().UTC()}
		sessLimitMu.Lock()
		sessLimits[req.UserID] = limit
		sessLimitMu.Unlock()
		// PG write-through
		if h.memMapRepo != nil {
			// (#426 R220) a failed persistence write previously still
			// answered 200 "enforced" and the limit silently vanished on
			// restart (#368-family). Keep the in-memory success but log
			// loudly - the R178 convention.
			if perr := h.memMapRepo.StoreJSON(r.Context(), "auth_session_limits_json", req.UserID, map[string]any{
				"user_id": req.UserID, "max_sessions": req.MaxSessions,
				"strategy": req.Strategy, "enforced": true,
				"updated_at": time.Now().UTC(),
			}); perr != nil {
				slog.Error("session-limit: DB persist failed (limit lost on restart)", "error", perr, "user_id", pii.MaskUUID(req.UserID))
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "enforced", "user_id": req.UserID, "max_sessions": req.MaxSessions,
			"strategy": req.Strategy, "action": "oldest sessions terminated if exceeded",
		})
		return
	}
	if r.Method == http.MethodGet {
		// Try PG first, fall back to in-memory map
		if h.memMapRepo != nil {
			// (#608 R36) raw ListJSON is the pre-#166 uncapped/unscoped shape:
			// every user's limits across all tenants in one response. The
			// #166 R67 capped variant bounds the read.
			rows, lerr := h.memMapRepo.ListJSONLimit(r.Context(), "auth_session_limits_json", 500)
			if lerr != nil {
				// (#426 R220) a failed read previously surfaced as "no limits"
				// (fail-open reporting). Log and continue with the in-memory
				// fallback rather than reporting a clean empty state.
				slog.Error("session-limit: DB read failed, falling back to memory", "error", lerr)
			}
			if len(rows) > 0 {
				writeJSON(w, http.StatusOK, map[string]any{"limits": rows, "count": len(rows)})
				return
			}
		}
		sessLimitMu.RLock()
		result := make([]*SessionLimit, 0, len(sessLimits))
		for _, l := range sessLimits {
			result = append(result, l)
		}
		sessLimitMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"limits": result, "count": len(result)})
		return
	}
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}
