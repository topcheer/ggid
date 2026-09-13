package server

import (
	"encoding/json"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

type AccessReviewCampaign struct {
	CampaignID         string   `json:"campaign_id"`
	CampaignName       string   `json:"campaign_name"`
	Scope              string   `json:"scope"`
	Reviewers          []string `json:"reviewers"`
	Deadline           string   `json:"deadline"`
	RemindersEnabled   bool     `json:"reminders_enabled"`
	AutoRevokeOnExpiry bool     `json:"auto_revoke_on_expiry"`
	CompletionPct      float64  `json:"completion_pct"`
	Status             string   `json:"status"`
	CreatedAt          string   `json:"created_at"`
	ItemsTotal         int      `json:"items_total"`
	ItemsReviewed      int      `json:"items_reviewed"`
}

type CampaignRequest struct {
	CampaignName       string   `json:"campaign_name"`
	Scope              string   `json:"scope"`
	Reviewers          []string `json:"reviewers"`
	Deadline           string   `json:"deadline"`
	RemindersEnabled   bool     `json:"reminders_enabled"`
	AutoRevokeOnExpiry bool     `json:"auto_revoke_on_expiry"`
}

func (h *HTTPHandler) handleAccessReviewCampaigns(w http.ResponseWriter, r *http.Request) {
	// (#259 R105) admin gate: this path sits outside the gateway admin
	// prefixes, so the in-service gate is the ONLY authorization - any
	// authenticated user could previously create campaigns and read every
	// tenant's campaigns (List had no tenant predicate).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, terr := ggidtenant.FromContext(r.Context())
	if terr != nil {
		writeJSONError(w, http.StatusBadRequest, "missing tenant context")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req CampaignRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.CampaignName == "" {
			req.CampaignName = "Untitled Campaign"
		}
		if req.Scope == "" {
			req.Scope = "org"
		}
		// (#552 C8d R318) scope is a semantic enum (twin: policy
		// access_review_campaign "org"/"role"/"department") - it used to
		// persist any non-empty string.
		switch req.Scope {
		case "org", "role", "department":
		default:
			writeJSONError(w, http.StatusBadRequest, "scope must be org/role/department")
			return
		}
		if len(req.Reviewers) == 0 {
			req.Reviewers = []string{"admin@ggid.dev"}
		}
		// (#552 C8d R318) reviewer list caps (webhook-events canon 32/320).
		if len(req.Reviewers) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many reviewers (max 32)")
			return
		}
		for _, rv := range req.Reviewers {
			if len(rv) > 320 {
				writeJSONError(w, http.StatusBadRequest, "reviewer identifier too long (max 320 chars)")
				return
			}
		}
		if req.Deadline == "" {
			req.Deadline = time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02")
		}
		// (#552 C8d R318) Deadline used to accept any string verbatim - a
		// past/unparseable deadline alongside status "active" +
		// AutoRevokeOnExpiry is a self-contradicting campaign.
		dl, pErr := time.Parse("2006-01-02", req.Deadline)
		if pErr != nil {
			writeJSONError(w, http.StatusBadRequest, "deadline must be YYYY-MM-DD")
			return
		}
		if !dl.After(time.Now().UTC()) {
			writeJSONError(w, http.StatusBadRequest, "deadline must be in the future")
			return
		}
		camp := AccessReviewCampaign{
			CampaignID:         uuid.New().String(),
			CampaignName:       req.CampaignName,
			Scope:              req.Scope,
			Reviewers:          req.Reviewers,
			Deadline:           req.Deadline,
			RemindersEnabled:   req.RemindersEnabled,
			AutoRevokeOnExpiry: req.AutoRevokeOnExpiry,
			CompletionPct:      0,
			Status:             "active",
			CreatedAt:          time.Now().UTC().Format(time.RFC3339),
			ItemsTotal:         0,
			ItemsReviewed:      0,
		}
		// Persist to PG (tenant-bound, #259).
		if h.identityPolicyMap != nil {
			data := map[string]any{
				"campaign_name": camp.CampaignName, "scope": camp.Scope,
				"reviewers": camp.Reviewers, "deadline": camp.Deadline,
				"reminders_enabled": camp.RemindersEnabled, "auto_revoke_on_expiry": camp.AutoRevokeOnExpiry,
				"status": camp.Status, "created_at": camp.CreatedAt,
			}
			if err := h.identityPolicyMap.StoreWithTenant(r.Context(), "review_campaigns_store", camp.CampaignID, tc.TenantID, data); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist campaign")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(camp)
	case http.MethodGet:
		var campaigns []AccessReviewCampaign
		if h.identityPolicyMap != nil {
			rows, err := h.identityPolicyMap.ListForTenant(r.Context(), "review_campaigns_store", tc.TenantID)
			if err != nil {
				// (#622 R42) error was dropped: store fault fabricated empty 200.
				writeJSONError(w, http.StatusInternalServerError, "failed to load campaigns")
				return
			}
			for _, row := range rows {
				camp := AccessReviewCampaign{
					CampaignID:   getString(row, "id"),
					CampaignName: getString(row, "campaign_name"),
					Scope:        getString(row, "scope"),
					Deadline:     getString(row, "deadline"),
					Status:       getString(row, "status"),
					CreatedAt:    getString(row, "created_at"),
				}
				campaigns = append(campaigns, camp)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"campaigns": campaigns, "count": len(campaigns)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
