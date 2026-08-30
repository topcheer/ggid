package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// consentHistoryPool is set during server init (#53 R26 batch 3): consent
// history is backed by the real consent_records store.
var consentHistoryPool *pgxpool.Pool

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

	result := []consentHistoryEntry{}
	servedFromStore := false
	// (#53 R26 batch 3) Real backing: consent_records rows map to history
	// events (status active -> granted, withdrawn -> revoked). The in-memory
	// store below remains only as a test/dev fallback without a pool.
	if consentHistoryPool != nil {
		userID := r.Header.Get("X-User-ID")
		tenantID := r.Header.Get("X-Tenant-ID")
		if uid, uerr := uuid.Parse(userID); uerr == nil && uid != uuid.Nil {
			if tid, terr := uuid.Parse(tenantID); terr == nil && tid != uuid.Nil {
				rows, qerr := consentHistoryPool.Query(r.Context(), `
					SELECT id, client_id, scopes, status, granted_at, withdrawn_at
					FROM consent_records
					WHERE tenant_id=$1 AND user_id=$2::text
					ORDER BY granted_at DESC LIMIT 200`, tid, uid.String())
				if qerr == nil {
					for rows.Next() {
						var id, clientID string
						var scopes []string
						var status string
						var grantedAt time.Time
						var withdrawnAt *time.Time
						if serr := rows.Scan(&id, &clientID, &scopes, &status, &grantedAt, &withdrawnAt); serr != nil {
							continue
						}
						action := "granted"
						ts := grantedAt.Format(time.RFC3339)
						if status == "withdrawn" {
							action = "revoked"
							if withdrawnAt != nil {
								ts = withdrawnAt.Format(time.RFC3339)
							}
						}
						if clientFilter != "" && clientID != clientFilter {
							continue
						}
						if actionFilter != "" && action != actionFilter {
							continue
						}
						result = append(result, consentHistoryEntry{
							ID: id, ClientID: clientID, UserID: userID,
							Scopes: scopes, Action: action, Timestamp: ts,
						})
					}
					rows.Close()
					servedFromStore = true
				}
			}
		}
	}
	if !servedFromStore {
		consentHistoryStore.RLock()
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
	}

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
