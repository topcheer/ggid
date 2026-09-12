package server

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// RevocableSession represents a trackable session for admin revocation.
type RevocableSession struct {
	SessionID string     `json:"session_id"`
	UserID    string     `json:"user_id"`
	TenantID  string     `json:"tenant_id"`
	TokenJTI  string     `json:"token_jti"`
	CreatedAt time.Time  `json:"created_at"`
	Revoked   bool       `json:"revoked"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// sessionRevocationStore holds sessions for revocation tracking.
type sessionRevocationStore struct {
	mu          sync.RWMutex
	sessions    map[string]*RevocableSession // keyed by session_id
	byUser      map[string][]string          // user_id → session_ids
	revokedJTIs map[string]bool              // revoked token JTIs
}

var sessionStore = &sessionRevocationStore{
	sessions:    make(map[string]*RevocableSession),
	byUser:      make(map[string][]string),
	revokedJTIs: make(map[string]bool),
}

// IsSessionRevoked checks if a token JTI has been revoked.
func IsSessionRevoked(jti string) bool {
	sessionStore.mu.RLock()
	defer sessionStore.mu.RUnlock()
	return sessionStore.revokedJTIs[jti]
}

// POST /api/v1/auth/sessions/revoke — admin batch revoke sessions.
// Body: {"user_ids": ["..."], "session_ids": ["..."], "reason": "..."}
// Returns: {"revoked_count": N, "failed": [...]}
func (h *Handler) handleRevokeSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: admin-only endpoint — requires platform:admin or tenant:admin scope.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// SECURITY: tenant isolation — verify caller's tenant.
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatformAdmin := hasPlatformAdminScope(r)
	if callerTenant == "" && !isPlatformAdmin {
		writeError(w, http.StatusForbidden, "X-Tenant-ID header required")
		return
	}

	var req struct {
		UserIDs    []string `json:"user_ids"`
		SessionIDs []string `json:"session_ids"`
		Reason     string   `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if len(req.UserIDs) == 0 && len(req.SessionIDs) == 0 {
		writeError(w, http.StatusBadRequest, "user_ids or session_ids required")
		return
	}

	// (#R197 ledger V1, sa-164/sa-166 P2) entry-count cap, mirroring
	// tap_handler.go:203 (100) and policy http.go:704 (1000): the byte cap
	// alone allowed ~26k UserIDs (1MB / ~40B per UUID string) each fanning
	// into a serial DB+Redis+refresh-token RevokeUser roundtrip inside a
	// single admin request.
	if len(req.UserIDs) > 100 || len(req.SessionIDs) > 100 {
		writeError(w, http.StatusBadRequest, "at most 100 user_ids and 100 session_ids per request")
		return
	}

	if req.Reason == "" {
		req.Reason = "admin_batch_revocation"
	}

	revokedCount := 0
	var failed []map[string]string

	// Delegate user-based revocation to SessionRevocationManager (DB + Redis + refresh tokens).
	if len(req.UserIDs) > 0 {
		if h.revocationMgr == nil {
			writeError(w, http.StatusServiceUnavailable, "revocation manager not configured")
			return
		}
		for _, uidStr := range req.UserIDs {
			uid, err := uuid.Parse(uidStr)
			if err != nil {
				failed = append(failed, map[string]string{
					"user_id": uidStr,
					"error":   "invalid user_id",
				})
				continue
			}
			// Resolve tenant: use caller's tenant for non-platform:admin.
			targetTenant := callerTenant
			if isPlatformAdmin {
				// Platform admin can specify any tenant via body; default to caller's.
				targetTenant = callerTenant
			}
			tid, err := uuid.Parse(targetTenant)
			if err != nil {
				failed = append(failed, map[string]string{
					"user_id": uidStr,
					"error":   "could not resolve tenant for revocation",
				})
				continue
			}
			result, err := h.revocationMgr.RevokeUser(r.Context(), tid, uid, req.Reason)
			if err != nil {
				failed = append(failed, map[string]string{
					"user_id": uidStr,
					"error":   "revocation failed",
				})
				continue
			}
			revokedCount += result.SessionsRevoked
		}
	}

	// Session ID-based revocation: blocklist JTIs via the in-memory store.
	// This covers tokens issued before DB-backed session tracking was available.
	if len(req.SessionIDs) > 0 {
		sessionStore.mu.Lock()
		for _, sid := range req.SessionIDs {
			sess, ok := sessionStore.sessions[sid]
			if !ok {
				// Session not tracked in memory — cannot revoke by ID.
				failed = append(failed, map[string]string{
					"session_id": sid,
					"error":      "session not found (use user_id for DB-backed revocation)",
				})
				continue
			}
			// (#538 V2 R311) a session with an EMPTY TenantID used to bypass
			// this check entirely (tenant admin could revoke it + blacklist
			// its JTI). Un-tenanted sessions are now platform-admin-only to
			// revoke: their ownership cannot be established.
			if !isPlatformAdmin && callerTenant != "" && (sess.TenantID == "" || sess.TenantID != callerTenant) {
				failed = append(failed, map[string]string{
					"session_id": sid,
					"error":      "cross-tenant revocation denied",
				})
				continue
			}
			if sess.Revoked {
				failed = append(failed, map[string]string{
					"session_id": sid,
					"error":      "already revoked",
				})
				continue
			}
			now := time.Now().UTC()
			sess.Revoked = true
			sess.RevokedAt = &now
			if sess.TokenJTI != "" {
				sessionStore.revokedJTIs[sess.TokenJTI] = true
			}
			revokedCount++
		}
		sessionStore.mu.Unlock()
	}

	if failed == nil {
		failed = []map[string]string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "completed",
		"revoked_count": revokedCount,
		"failed":        failed,
		"reason":        req.Reason,
		"revoked_at":    time.Now().UTC().Format(time.RFC3339),
	})
}
