package server

import (
	"context"
	"github.com/google/uuid"
	"net/http"
	"sync"
	"time"
)

type BreachWarning struct {
	UserID       string    `json:"user_id"`
	Warning      bool      `json:"warning"`
	BreachCount  int       `json:"breach_count"`
	LastCheck    time.Time `json:"last_check"`
	ForcedChange bool      `json:"forced_password_change"`
}

var (
	breachWarnMu   sync.RWMutex
	breachWarnings = make(map[string]*BreachWarning)
)

// GET /api/v1/auth/breach-warnings?user_id=X
func (h *Handler) handleBreachWarnings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	userID := r.URL.Query().Get("user_id")
	if userID == "" {
		writeError(w, http.StatusBadRequest, "user_id required")
		return
	}
	// (#420 R217) breach status (HIBP leak state) is sensitive per-user
	// data: the query key was previously any non-empty string with no
	// gate - an unauthenticated direct-to-auth caller (#410 shape) could
	// probe any user's breach state. Validate the key and require an
	// admin scope (no session-ownership resolution exists here, so the
	// admin gate is the enforceable predicate).
	if _, err := uuid.Parse(userID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}
	// (#458 R266) warnings are user_id-keyed with ZERO tenant attribution
	// in storage - cross-user here is cross-tenant, so the write/read arm
	// is platform-only (biometric/device_binding precedent from R248).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	breachWarnMu.RLock()
	warn, ok := breachWarnings[userID]
	breachWarnMu.RUnlock()
	if !ok {
		// Try PG first
		if h.memMapRepo != nil {
			row, gerr := h.memMapRepo.GetJSON(r.Context(), "auth_breach_warnings_json", userID)
			// (#R192 ledger V1) an unreadable store must fail visibly: the
			// zero-value fallback below would answer a clean
			// breach_warning:false while the DB is down - a breach control
			// never defaults to "no breach" on infrastructure failure.
			if gerr != nil {
				writeError(w, http.StatusServiceUnavailable, "breach state unavailable")
				return
			}
			if row != nil {
				warning, _ := row["warning"].(bool)
				breachCount, _ := row["breach_count"].(float64)
				forcedChange, _ := row["forced_password_change"].(bool)
				lastCheckStr, _ := row["last_check"].(string)
				writeJSON(w, http.StatusOK, map[string]any{
					"user_id": userID, "breach_warning": warning,
					"breach_count": int(breachCount), "forced_password_change": forcedChange,
					"last_check": lastCheckStr, "redirect_to_change": warning,
				})
				return
			}
		}
		warn = &BreachWarning{UserID: userID, Warning: false, BreachCount: 0}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":                userID,
		"breach_warning":         warn.Warning,
		"breach_count":           warn.BreachCount,
		"forced_password_change": warn.ForcedChange,
		"last_check":             warn.LastCheck.Format(time.RFC3339),
		"redirect_to_change":     warn.Warning,
	})
}

// SetBreachWarning is called by login handler after HIBP check
func SetBreachWarning(userID string, breachCount int) {
	bw := &BreachWarning{
		UserID: userID, Warning: breachCount > 0, BreachCount: breachCount,
		LastCheck: time.Now().UTC(), ForcedChange: breachCount > 0,
	}
	breachWarnMu.Lock()
	breachWarnings[userID] = bw
	breachWarnMu.Unlock()
	// PG write-through
	if globalMemMapRepo != nil {
		globalMemMapRepo.StoreJSON(context.Background(), "auth_breach_warnings_json", userID, map[string]any{
			"user_id": userID, "warning": bw.Warning,
			"breach_count": breachCount, "forced_password_change": bw.ForcedChange,
			"last_check": bw.LastCheck,
		})
	}
}
