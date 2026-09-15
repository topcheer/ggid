package server

import (
	"encoding/json"
	"net/http"
	"sync"
)

// LoginPolicy defines the login security policy for a tenant.
type LoginPolicy struct {
	MaxAttempts            int `json:"max_attempts"`
	LockoutDurationMinutes int `json:"lockout_duration_minutes"`
}

var (
	loginPolicyMu sync.RWMutex
	loginPolicy   = LoginPolicy{
		MaxAttempts:            5,
		LockoutDurationMinutes: 30,
	}
)

// GET/PUT /api/v1/auth/login-policy
func (h *Handler) handleLoginPolicy(w http.ResponseWriter, r *http.Request) {
	// (#719 R76 sa-49 follow-up) whole-handler platform:admin gate - this
	// tenth face was missed by the umbrella pass: PUT mutates the shared
	// in-memory loginPolicy with zero scope check while the gateway
	// defaultAdminPrefixes had no /api/v1/auth/login-policy entry.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		loginPolicyMu.RLock()
		policy := loginPolicy
		loginPolicyMu.RUnlock()
		writeJSON(w, http.StatusOK, policy)

	case http.MethodPut:
		var req LoginPolicy
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.MaxAttempts < 1 || req.MaxAttempts > 100 {
			writeError(w, http.StatusBadRequest, "max_attempts must be between 1 and 100")
			return
		}
		if req.LockoutDurationMinutes < 1 || req.LockoutDurationMinutes > 1440 {
			writeError(w, http.StatusBadRequest, "lockout_duration_minutes must be between 1 and 1440")
			return
		}

		loginPolicyMu.Lock()
		loginPolicy = req
		loginPolicyMu.Unlock()

		writeJSON(w, http.StatusOK, req)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
