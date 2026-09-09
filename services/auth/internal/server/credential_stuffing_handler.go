package server

import (
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"
)

type BlockedIP struct {
	IP        string    `json:"ip"`
	Reason    string    `json:"reason"`
	BlockedAt time.Time `json:"blocked_at"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	Auto      bool      `json:"auto"`
}

var (
	credStuffingMu  sync.RWMutex
	credStuffingIPs = make(map[string]*BlockedIP)
	autoBlockRules  = []map[string]any{
		{"rule": "failed_logins_threshold", "value": 10, "window_minutes": 5, "action": "block_1h"},
		{"rule": "unique_user_attempts", "value": 15, "window_minutes": 10, "action": "block_24h"},
		{"rule": "known_credential_stuffing_pattern", "action": "block_permanent"},
	}
)

// handleDetectCredentialStuffing is an alias for the detection endpoint
func (h *Handler) handleDetectCredentialStuffing(w http.ResponseWriter, r *http.Request) {
	h.handleCredentialStuffing(w, r)
}

// POST /api/v1/auth/credential-stuffing/block — manually block IP
// GET /api/v1/auth/credential-stuffing/blocked — list blocked IPs + rules
// POST /api/v1/auth/detect-credential-stuffing — detect credential stuffing attempts
func (h *Handler) handleCredentialStuffing(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			IP       string `json:"ip"`
			Reason   string `json:"reason"`
			Duration string `json:"duration"` // e.g. "1h", "24h", "permanent"
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.IP == "" {
			writeError(w, http.StatusBadRequest, "ip required")
			return
		}
		// (#419 R216) the key was previously any non-empty string (no
		// net.ParseIP, no cap) on an ungated route - an unbounded
		// attacker-keyed store (#417 family). Validate the IP and require
		// an admin scope (IP blocklists are an admin-plane control).
		if net.ParseIP(req.IP) == nil {
			writeError(w, http.StatusBadRequest, "invalid ip")
			return
		}
		if !hasAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}

		now := time.Now().UTC()
		expiry := now.Add(1 * time.Hour)
		switch req.Duration {
		case "24h":
			expiry = now.Add(24 * time.Hour)
		case "permanent":
			expiry = time.Time{} // zero = no expiry
		}
		blocked := &BlockedIP{IP: req.IP, Reason: req.Reason, BlockedAt: now, ExpiresAt: expiry, Auto: false}
		credStuffingMu.Lock()
		credStuffingIPs[req.IP] = blocked
		// (#419 R216) prune expired non-permanent entries on insert -
		// the map previously never deleted anything.
		now2 := time.Now().UTC()
		for k, v := range credStuffingIPs {
			if !v.ExpiresAt.IsZero() && v.ExpiresAt.Before(now2) {
				delete(credStuffingIPs, k)
			}
		}
		credStuffingMu.Unlock()
		// PG write-through
		if h.memMapRepo != nil {
			h.memMapRepo.StoreJSON(r.Context(), "auth_cred_stuffing_json", req.IP, map[string]any{
				"ip": req.IP, "reason": req.Reason,
				"blocked_at": now, "expires_at": expiry, "auto": false,
			})
			// (#459 R249) the in-memory sweep (#419) never touched PG rows
			// and read-side filtering (#425) masked it: expired blocks piled
			// up forever. Best-effort sweep on insert (permanent rows stay).
			_ = h.memMapRepo.SweepExpiredJSON(r.Context(), "auth_cred_stuffing_json")
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "blocked", "ip": req.IP, "blocked_at": now})
		return
	}

	if r.Method == http.MethodGet {
		// (#458 R246 sa-130) the blocklist GET had NO gate - unauthenticated
		// direct-to-auth callers could enumerate blocked IPs + rules. The
		// data is platform-level (IP-keyed), so the OR-admin gate matches
		// the POST arm's existing #419 predicate (both stay OR-admin;
		// platform-only tightening is the shared P3 for this family).
		if !hasAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}
		// Try PG first, fall back to in-memory map
		if h.memMapRepo != nil {
			// (#459 R249) bounded read: the table is event-fed (one row per
			// block) and grows unboundedly; the full scan is capped now.
			rows, _ := h.memMapRepo.ListJSONLimit(r.Context(), "auth_cred_stuffing_json", 1000)
			// (#425 R219) the in-memory sweep (#419) never touched PG rows,
			// so expired blocks were reported as active forever. Filter
			// expired entries at read time; permanent (zero/absent expiry)
			// and unparseable rows stay visible.
			active := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				if expiredBlockedIPRow(row) {
					continue
				}
				active = append(active, row)
			}
			if len(active) > 0 {
				writeJSON(w, http.StatusOK, map[string]any{
					"blocked_ips": active, "total_blocked": len(active),
					"auto_block_rules": autoBlockRules,
				})
				return
			}
		}
		credStuffingMu.RLock()
		blocked := make([]*BlockedIP, 0, len(credStuffingIPs))
		for _, b := range credStuffingIPs {
			blocked = append(blocked, b)
		}
		credStuffingMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"blocked_ips":      blocked,
			"total_blocked":    len(blocked),
			"auto_block_rules": autoBlockRules,
		})
		return
	}

	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// expiredBlockedIPRow reports whether a persisted blocked-IP row (as
// returned by ListJSON) carries an expires_at in the past. Rows without a
// parseable expiry (permanent or malformed) are treated as active.
func expiredBlockedIPRow(row map[string]any) bool {
	var exp time.Time
	switch v := row["expires_at"].(type) {
	case time.Time:
		exp = v
	case string:
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return false
		}
		exp = t
	default:
		return false
	}
	return !exp.IsZero() && exp.Before(time.Now().UTC())
}
