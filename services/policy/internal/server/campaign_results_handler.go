package httpserver

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
)

type CampaignResult struct {
	CampaignID string `json:"campaign_id"`
	ItemID     string `json:"item_id"`
	UserID     string `json:"user_id"`
	RoleID     string `json:"role_id"`
	Decision   string `json:"decision"`
}

func (s *HTTPServer) handleCampaignResults(w http.ResponseWriter, r *http.Request, campaignID string) {
	// (#958 R59 continuation) zero gate + no tenant binding on either
	// verb: POST wrote cross-tenant rows from a body-supplied campaign_id
	// and GET listed every tenant's results. Mirrors the campaign verbs
	// fixed in the same commit family.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req CampaignResult
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// Path segment is authoritative - body-supplied campaign_id is
		// never trusted (auto_assign canon, http.go:2905).
		req.CampaignID = campaignID
		req.ItemID = uuid.New().String()
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_campaign_results", req.ItemID, map[string]any{
				"campaign_id": req.CampaignID, "user_id": req.UserID,
				"role_id": req.RoleID, "decision": req.Decision,
				"tenant_id": tenantID,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, req)
	case http.MethodGet:
		cid := r.URL.Query().Get("campaign_id")
		var result []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_campaign_results")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			for _, row := range rows {
				// (#958 R59) row-level tenant binding: rows are tagged with
				// the caller tenant at write time; pre-fix rows carry no tag
				// and stay hidden (fail-closed).
				if pmGetString(row, "tenant_id") != tenantID {
					continue
				}
				if cid != "" && pmGetString(row, "campaign_id") != cid {
					continue
				}
				result = append(result, row)
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
