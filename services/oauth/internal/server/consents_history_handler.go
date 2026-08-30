package server

import (
	"net/http"
	"sync"
	"time"
)

// consentHistoryEntry represents a consent grant or revocation event.
type consentHistoryEntry struct {
	ID        string   `json:"id"`
	ClientID  string   `json:"client_id"`
	UserID    string   `json:"user_id"`
	Scopes    []string `json:"scopes"`
	Action    string   `json:"action"` // granted, revoked, modified
	Timestamp string   `json:"timestamp"`
	IPAddress string   `json:"ip_address"`
}

var consentHistoryStore = struct {
	sync.RWMutex
	entries []consentHistoryEntry
}{entries: []consentHistoryEntry{
	// (#53 R24) Fabricated demo entries (user-001/web-app/192.168.1.x)
	// removed: this API served hardcoded fake consent events as real
	// history. Real backing = consent_records store (follow-up).
},
}

// GET /api/v1/oauth/consents/history?client_id=X&user_id=Y&action=granted
func handleConsentsHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	clientFilter := r.URL.Query().Get("client_id")
	userFilter := r.URL.Query().Get("user_id")
	actionFilter := r.URL.Query().Get("action")

	consentHistoryStore.RLock()
	result := []consentHistoryEntry{}
	for _, e := range consentHistoryStore.entries {
		if clientFilter != "" && e.ClientID != clientFilter {
			continue
		}
		if userFilter != "" && e.UserID != userFilter {
			continue
		}
		if actionFilter != "" && e.Action != actionFilter {
			continue
		}
		result = append(result, e)
	}
	consentHistoryStore.RUnlock()

	// Summary
	byAction := map[string]int{}
	byClient := map[string]int{}
	for _, e := range result {
		byAction[e.Action]++
		byClient[e.ClientID]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"history":    result,
		"total":      len(result),
		"by_action":  byAction,
		"by_client":  byClient,
		"checked_at": time.Now().UTC().Format(time.RFC3339),
	})
}
