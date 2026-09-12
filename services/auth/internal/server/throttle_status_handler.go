package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// throttleState tracks login attempt throttling per user.
type throttleState struct {
	UserID         string `json:"user_id"`
	IsThrottled    bool   `json:"is_throttled"`
	FailedAttempts int    `json:"failed_attempts"`
	MaxAttempts    int    `json:"max_attempts"`
	DelaySeconds   int    `json:"delay_seconds"`
	ResetAt        string `json:"reset_at"`
	LastAttempt    string `json:"last_attempt"`
}

var throttleTracker = struct {
	sync.RWMutex
	states map[string]*throttleState
}{states: make(map[string]*throttleState)}

// throttleStateMaxEntries caps the in-memory tracker (#86 R38): the POST
// body's user_id is caller-chosen, so without an eviction pass the map is
// attacker-bounded. When the cap is exceeded, expired/idle entries are swept.
const throttleStateMaxEntries = 10000

// evictExpiredThrottleLocked drops entries whose throttle window has reset or
// that have been idle for 24h. Caller must hold the write lock.
func evictExpiredThrottleLocked(now time.Time) {
	for k, st := range throttleTracker.states {
		if st.ResetAt != "" {
			if t, err := time.Parse(time.RFC3339, st.ResetAt); err == nil && now.After(t) {
				delete(throttleTracker.states, k)
				continue
			}
		}
		if st.LastAttempt != "" {
			if t, err := time.Parse(time.RFC3339, st.LastAttempt); err == nil && now.Sub(t) > 24*time.Hour {
				delete(throttleTracker.states, k)
			}
		}
	}
}

// GET /api/v1/auth/throttle-status?user_id=X
// POST /api/v1/auth/throttle-status — record a failed attempt (for testing)
func (h *Handler) handleThrottleStatus(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		userID := r.URL.Query().Get("user_id")
		if userID == "" {
			writeError(w, http.StatusBadRequest, "user_id is required")
			return
		}

		// (#86 R38) All reads AND expiry-resets happen under the WRITE lock on a
		// COPY - the old code wrote the shared state fields after RUnlock,
		// racing POST's FailedAttempts++ and letting a concurrent GET zero a
		// just-incremented brute-force counter. PG IO runs outside the lock.
		throttleTracker.Lock()
		state, exists := throttleTracker.states[userID]
		if !exists {
			throttleTracker.Unlock()
			// Try PG first
			if h.memMapRepo != nil {
				if row, _ := h.memMapRepo.GetJSON(r.Context(), "auth_throttle_states_json", userID); row != nil {
					writeJSON(w, http.StatusOK, row)
					return
				}
			}
			writeJSON(w, http.StatusOK, &throttleState{
				UserID:         userID,
				IsThrottled:    false,
				FailedAttempts: 0,
				MaxAttempts:    5,
				DelaySeconds:   0,
				ResetAt:        "",
			})
			return
		}

		reset := false
		if state.ResetAt != "" {
			resetTime, err := time.Parse(time.RFC3339, state.ResetAt)
			if err == nil && time.Now().UTC().After(resetTime) {
				state.IsThrottled = false
				state.FailedAttempts = 0
				state.DelaySeconds = 0
				state.ResetAt = ""
				reset = true
			}
		}
		cp := *state
		throttleTracker.Unlock()

		if reset && h.memMapRepo != nil {
			// PG write-through (reset)
			h.memMapRepo.StoreJSON(r.Context(), "auth_throttle_states_json", userID, map[string]any{
				"user_id": cp.UserID, "is_throttled": false,
				"failed_attempts": 0, "max_attempts": cp.MaxAttempts,
				"delay_seconds": 0, "reset_at": "",
				"last_attempt": cp.LastAttempt,
			})
		}

		writeJSON(w, http.StatusOK, cp)

	case http.MethodPost:
		var req struct {
			UserID string `json:"user_id"`
			Action string `json:"action"` // "fail" or "reset"
		}
		if err := readJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#86 R38) user_id must be a valid UUID - the old uuid.New() fallback
		// for missing IDs leaked an unbounded stream of random-keyed entries
		// (each with a PG write-through), and free-text IDs made the map
		// attacker-keyed.
		if req.UserID == "" {
			writeError(w, http.StatusBadRequest, "user_id is required")
			return
		}
		if _, err := uuid.Parse(req.UserID); err != nil {
			writeError(w, http.StatusBadRequest, "valid user_id is required")
			return
		}

		throttleTracker.Lock()
		defer throttleTracker.Unlock()

		state, exists := throttleTracker.states[req.UserID]
		if !exists {
			state = &throttleState{
				UserID:         req.UserID,
				FailedAttempts: 0,
				MaxAttempts:    5,
			}
			throttleTracker.states[req.UserID] = state
		}

		// (#544 V2 R313) the switch below covers only reset/fail/"" with no
		// default - an unknown action was a no-op but still got the PG
		// write-through + 200 (fabricated success, #541 W1 family). Reject
		// up front instead.
		switch req.Action {
		case "reset", "fail", "":
		default:
			writeError(w, http.StatusBadRequest, "unsupported action (reset|fail)")
			return
		}

		switch req.Action {
		case "reset":
			state.IsThrottled = false
			state.FailedAttempts = 0
			state.DelaySeconds = 0
			state.ResetAt = ""
		case "fail", "":
			state.FailedAttempts++
			state.LastAttempt = time.Now().UTC().Format(time.RFC3339)

			if state.FailedAttempts >= state.MaxAttempts {
				state.IsThrottled = true
				delay := state.FailedAttempts * state.FailedAttempts
				if delay > 3600 {
					delay = 3600
				}
				state.DelaySeconds = delay
				state.ResetAt = time.Now().UTC().Add(time.Duration(delay) * time.Second).Format(time.RFC3339)
			}
		}

		// (#86 R38) sweep expired/idle entries once the cap is exceeded so the
		// map cannot grow without bound on attacker-chosen keys.
		if len(throttleTracker.states) > throttleStateMaxEntries {
			evictExpiredThrottleLocked(time.Now().UTC())
		}

		// PG write-through
		if h.memMapRepo != nil {
			h.memMapRepo.StoreJSON(r.Context(), "auth_throttle_states_json", req.UserID, map[string]any{
				"user_id": state.UserID, "is_throttled": state.IsThrottled,
				"failed_attempts": state.FailedAttempts, "max_attempts": state.MaxAttempts,
				"delay_seconds": state.DelaySeconds, "reset_at": state.ResetAt,
				"last_attempt": state.LastAttempt,
			})
		}

		writeJSON(w, http.StatusOK, state)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// readJSONBody is a helper to decode JSON request bodies.
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	return jsonUnmarshalBody(w, r, v)
}
