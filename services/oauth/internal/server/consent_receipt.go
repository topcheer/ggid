package server

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// ConsentReceipt is a GDPR-compliant record of user consent.
type ConsentReceipt struct {
	ID             string     `json:"id"`
	UserID         string     `json:"user_id"`
	ClientID       string     `json:"client_id"`
	Purpose        string     `json:"purpose"`
	DataCategories []string   `json:"data_categories"`
	ThirdParties   []string   `json:"third_parties"`
	Retention      string     `json:"retention"`
	WithdrawURL    string     `json:"withdraw_url"`
	GrantedAt      time.Time  `json:"granted_at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

// receiptCache provides test/dev fallback when no DB is available.
var receiptCache sync.Map

// (#940 R52) RecordConsentReceipt removed: zero callers repo-wide. It was
// the ONLY writer of oauth_consent_receipts (and receiptCache) - the GET
// receipt route now only serves rows written before its removal. Revisit
// if the consent flow should persist GDPR receipts again (thread r.Context
// through the grant path when reintroducing).

// receiptCacheMax bounds the in-memory consent receipt cache.
const receiptCacheMax = 1024

// GET /api/v1/oauth/consent/{id}/receipt — get GDPR-compliant consent receipt.
func handleConsentReceipt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	// (#865 R65) SECURITY: verify ownership BEFORE serving - the sibling
	// revoke leg got this in the R-cron P1-3 BOLA fix (server.go:4082) but
	// this read leg stayed open: knowing a consent ID returned someone
	// else's GDPR receipt (user_id/client_id/data_categories/third_parties).
	// The receipt store has no tenant column, so user-level ownership via
	// the gateway-injected X-User-ID is the enforceable check. A mismatch
	// answers 404 (no existence oracle).
	userID := r.Header.Get("X-User-ID")
	if userID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "authentication required"}})
		return
	}

	// Extract consent ID from path: /api/v1/oauth/consent/{id}/receipt
	pathParts := splitPath(r.URL.Path)
	if len(pathParts) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "consent ID required"})
		return
	}
	consentID := pathParts[4]

	if mapRepoVar != nil {
		data, err := mapRepoVar.Get(r.Context(), "oauth_consent_receipts", consentID)
		if err == nil {
			if owner, _ := data["user_id"].(string); owner != userID {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "consent receipt not found"})
				return
			}
			writeJSON(w, http.StatusOK, data)
			return
		}
	}
	if v, ok := receiptCache.Load(consentID); ok {
		if rr, ok2 := v.(*ConsentReceipt); ok2 && rr.UserID == userID {
			writeJSON(w, http.StatusOK, rr)
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "consent receipt not found"})
}

func splitPath(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
}
