package server

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// consentHistoryPool is set during server init (#53 R26 batch 3): consent
// history is backed by the real consent_records store.
var consentHistoryPool *pgxpool.Pool

// consentHistorySQL is the pinned history query (#53 R27 regression): the
// shape test in consent_store_wiring_test.go asserts the tenant filter
// (incl. the legacy uuid.Nil merge), the user_id::text cast, and LIMIT 200
// survive refactors - the pool type is concrete, so SQL-shape pinning is
// the honest equivalent of a mirrorPool routing assertion.
const consentHistorySQL = `
	SELECT id, client_id, scopes, status, granted_at, withdrawn_at
	FROM consent_records
	WHERE (tenant_id=$1 OR tenant_id='00000000-0000-0000-0000-000000000000') AND user_id=$2::text
	ORDER BY granted_at DESC LIMIT 200`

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

	// (#53 R27) Identity contract parity with /consent/list: gateway-injected
	// identity is required (401), malformed or nil UUIDs rejected (400), and a
	// store failure is a 500 - never a silent 200-with-empty that reports
	// "no consent history" during a DB outage.
	userID := r.Header.Get("X-User-ID")
	tenantID := r.Header.Get("X-Tenant-ID")
	if userID == "" || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "authentication required"}})
		return
	}
	uid, uerr := uuid.Parse(userID)
	tid, terr := uuid.Parse(tenantID)
	if uerr != nil || terr != nil || uid == uuid.Nil || tid == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid user or tenant id"}})
		return
	}

	result := []consentHistoryEntry{}
	// (#53 R26 batch 3) Real backing: consent_records rows map to history
	// events (status active -> granted, withdrawn -> revoked). The in-memory
	// store below remains only as a test/dev fallback without a pool.
	// (#53 R27) Legacy rows (pre-fix tenant_id = uuid.Nil) are merged with the
	// same clause identity's consent registry uses, so both consent surfaces
	// show the caller the same set of records.
	if consentHistoryPool != nil {
		rows, qerr := consentHistoryPool.Query(r.Context(), consentHistorySQL, tid, uid.String())
		if qerr != nil {
			slog.Warn("consents history query failed", "error", qerr)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to load consent history"}})
			return
		}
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
		// (#53 R28) Mid-stream failures (pg_terminate_backend / network
		// reset / ctx cancel) make rows.Next() return false early - without
		// this check the handler returned 200 with a silently truncated list.
		if err := rows.Err(); err != nil {
			rows.Close()
			slog.Warn("consents history stream failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to load consent history"}})
			return
		}
		rows.Close()
	} else {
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
