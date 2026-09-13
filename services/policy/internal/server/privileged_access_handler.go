package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

type PrivilegedAccount struct {
	UserID        string     `json:"user_id"`
	Username      string     `json:"username"`
	Roles         []string   `json:"roles"`
	GrantedAt     time.Time  `json:"granted_at"`
	Justification string     `json:"justification"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

var (
	paMu       sync.RWMutex
	paAccounts = []PrivilegedAccount{
		{UserID: "u-001", Username: "admin", Roles: []string{"admin", "auditor"}, GrantedAt: time.Now().Add(-720 * time.Hour), Justification: "break-glass"},
		{UserID: "u-004", Username: "bwang", Roles: []string{"manager", "compliance"}, GrantedAt: time.Now().Add(-48 * time.Hour), Justification: "quarterly audit"},
	}
)

// GET /api/v1/policies/privileged-access
// POST /api/v1/policies/privileged-access/revoke
func (s *HTTPServer) handlePrivilegedAccess(w http.ResponseWriter, r *http.Request) {
	// (#589 R30) both methods gate: POST is a destructive write and the GET
	// enumerates break-glass account registrations.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method == http.MethodPost {
		var req struct {
			UserIDs []string `json:"user_ids"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		want := make(map[string]bool, len(req.UserIDs))
		for _, uid := range req.UserIDs {
			want[uid] = true
		}
		// (#589 R30) the old code WIPED the whole registry whenever
		// user_ids was non-empty (then looped over the emptied slice as
		// dead code) and reported revoked_count=len(req.UserIDs). Honest
		// semantics now: remove exactly the matched accounts and count them.
		revoked := 0
		paMu.Lock()
		kept := paAccounts[:0]
		for _, pa := range paAccounts {
			if want[pa.UserID] {
				revoked++
				continue
			}
			kept = append(kept, pa)
		}
		paAccounts = kept
		paMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "revoked", "revoked_count": revoked})
		return
	}
	paMu.RLock()
	result := make([]PrivilegedAccount, len(paAccounts))
	copy(result, paAccounts)
	paMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"privileged_accounts": result, "count": len(result)})
}
