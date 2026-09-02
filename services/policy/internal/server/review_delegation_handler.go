package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// reviewDelegation represents a delegated access review.
type reviewDelegation struct {
	ID               string `json:"id"`
	TenantID         string `json:"tenant_id"`
	CampaignID       string `json:"campaign_id"`
	OriginalReviewer string `json:"original_reviewer"`
	DelegatedTo      string `json:"delegated_to"`
	Scope            string `json:"scope"`
	ExpiresAt        string `json:"expires_at"`
	Status           string `json:"status"` // active, expired, revoked
	CreatedAt        string `json:"created_at"`
}

var reviewDelegationStore = struct {
	sync.RWMutex
	data map[string]*reviewDelegation
}{data: make(map[string]*reviewDelegation)}

// POST /api/v1/policies/access-reviews/delegate — create delegation
// GET  /api/v1/policies/access-reviews/delegated — list delegations
func (s *HTTPServer) handleReviewDelegation(w http.ResponseWriter, r *http.Request) {
	// SECURITY: POST creates delegation on behalf of another user — require admin.
	// GET returns delegations filtered by tenant (no admin needed).
	if r.Method == http.MethodPost {
		scopes := r.Header.Get("X-Scopes")
		if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required to create delegations")
			return
		}
	}
	switch r.Method {
	case http.MethodPost:
		var req struct {
			CampaignID       string `json:"campaign_id"`
			OriginalReviewer string `json:"original_reviewer"`
			DelegatedTo      string `json:"delegated_to"`
			Scope            string `json:"scope"`
			ExpiresAt        string `json:"expires_at"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.OriginalReviewer == "" || req.DelegatedTo == "" {
			writeJSONError(w, http.StatusBadRequest, "original_reviewer and delegated_to are required")
			return
		}
		if req.OriginalReviewer == req.DelegatedTo {
			writeJSONError(w, http.StatusBadRequest, "cannot delegate to self")
			return
		}

		expiresAt := req.ExpiresAt
		if expiresAt == "" {
			expiresAt = time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
		} else {
			// (#237 R94) validate at WRITE time: the auto-expiry check on
			// read silently swallows RFC3339 parse errors, so an unparsable
			// value kept the delegation active forever. Fail closed here
			// and cap the duration (90 days) - validate-on-read is the
			// fail-open anti-pattern.
			exp, perr := time.Parse(time.RFC3339, expiresAt)
			if perr != nil {
				writeJSONError(w, http.StatusBadRequest, "expires_at must be RFC3339")
				return
			}
			if !exp.After(time.Now().UTC()) {
				writeJSONError(w, http.StatusBadRequest, "expires_at must be in the future")
				return
			}
			if exp.After(time.Now().UTC().Add(90 * 24 * time.Hour)) {
				writeJSONError(w, http.StatusBadRequest, "expires_at may not exceed 90 days")
				return
			}
		}

		// SECURITY: Record caller's tenant to isolate delegation records.
		tenantID := callerTenant(r)
		deg := &reviewDelegation{
			ID: uuid.New().String(), TenantID: tenantID, CampaignID: req.CampaignID,
			OriginalReviewer: req.OriginalReviewer, DelegatedTo: req.DelegatedTo,
			Scope: req.Scope, ExpiresAt: expiresAt,
			Status: "active", CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}

		reviewDelegationStore.Lock()
		reviewDelegationStore.data[deg.ID] = deg
		reviewDelegationStore.Unlock()

		writeJSON(w, http.StatusCreated, deg)

	case http.MethodGet:
		reviewer := r.URL.Query().Get("reviewer")
		status := r.URL.Query().Get("status")

		// SECURITY: Only return delegations belonging to the caller's tenant.
		tenantID := callerTenant(r)
		reviewDelegationStore.RLock()
		result := []*reviewDelegation{}
		now := time.Now().UTC()
		for _, d := range reviewDelegationStore.data {
			if d.TenantID != tenantID {
				continue
			}
			// Auto-expire
			if d.Status == "active" {
				if exp, err := time.Parse(time.RFC3339, d.ExpiresAt); err == nil && now.After(exp) {
					d.Status = "expired"
				}
			}
			if reviewer != "" && d.OriginalReviewer != reviewer && d.DelegatedTo != reviewer {
				continue
			}
			if status != "" && d.Status != status {
				continue
			}
			result = append(result, d)
		}
		reviewDelegationStore.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"delegations": result,
			"total":       len(result),
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
