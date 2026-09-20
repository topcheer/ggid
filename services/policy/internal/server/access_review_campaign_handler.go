package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/policy/internal/domain"
)

// ReviewCampaign represents an access review campaign.
type ReviewCampaign struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Scope       string     `json:"scope"`    // "org", "role", "department"
	ScopeID     string     `json:"scope_id"` // org ID, role ID, or dept ID
	ReviewerID  string     `json:"reviewer_id"`
	Deadline    time.Time  `json:"deadline"`
	Status      string     `json:"status"`             // "active", "completed", "expired"
	Decision    string     `json:"decision,omitempty"` // "approve", "revoke", "modify"
	Notes       string     `json:"notes,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	SubmittedAt *time.Time `json:"submitted_at,omitempty"`
}

// POST /api/v1/policies/access-reviews/campaigns          — create campaign
// GET  /api/v1/policies/access-reviews/campaigns/active   — list active campaigns
// POST /api/v1/policies/access-reviews/campaigns/{id}/submit — submit review
func (s *HTTPServer) handleReviewCampaigns(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/access-reviews/campaigns")

	if path == "" || path == "/" {
		if r.Method == http.MethodPost {
			s.createReviewCampaign(w, r)
			return
		}
		if r.Method == http.MethodGet {
			s.listReviewCampaigns(w, r)
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 2 && parts[1] == "submit" {
		s.submitReviewCampaign(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "results" {
		s.handleCampaignResults(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "recommendations" {
		s.handleCampaignRecommendations(w, r, parts[0])
		return
	}

	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *HTTPServer) handleReviewCampaignsActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !hasAdminScopeAny(r) {
		// (#958 R59) same in-service gate as the sibling campaign verbs.
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}

	var result []*ReviewCampaign
	if s.campaignRepo != nil {
		active, err := s.campaignRepo.ListActive(r.Context(), tenantID)
		if err != nil {
			// (#958 R59) DB fault fabricated an empty 200 (#956 canon).
			writeJSONError(w, http.StatusInternalServerError, "failed to load campaigns")
			return
		}
		for _, c := range active {
			if c.Status == "active" {
				result = append(result, c)
			}
		}
	}
	if result == nil {
		result = []*ReviewCampaign{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"campaigns": result,
		"count":     len(result),
	})
}

func (s *HTTPServer) createReviewCampaign(w http.ResponseWriter, r *http.Request) {
	// (#958 R59) in-service admin gate: the route relied on the gateway
	// admin prefix alone - a direct connect let any authenticated caller
	// mint campaigns (identity twin fixed in #259; policy leg now aligned).
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}
	var req struct {
		TenantID      string `json:"tenant_id"`
		Scope         string `json:"scope"`
		ScopeID       string `json:"scope_id"`
		ReviewerID    string `json:"reviewer_id"`
		DeadlineHours int    `json:"deadline_hours"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Scope == "" {
		writeJSONError(w, http.StatusBadRequest, "scope is required")
		return
	}
	if req.ReviewerID == "" {
		writeJSONError(w, http.StatusBadRequest, "reviewer_id is required")
		return
	}
	// (#958 R59) reviewer_id passed through verbatim before and the repo
	// swallowed the parse error, persisting uuid.Nil for garbage strings
	// (#948 canon: fail closed at the edge).
	reviewerID, rerr := uuid.Parse(req.ReviewerID)
	if rerr != nil {
		writeJSONError(w, http.StatusBadRequest, "reviewer_id must be a valid UUID")
		return
	}
	if req.DeadlineHours <= 0 {
		req.DeadlineHours = 168 // default 7 days
	}
	// (#568 D3 R324) sibling cap of access_request 720h (#471 R264):
	// >~2.56e6 hours wraps the Duration negative (past-deadline campaign)
	// and huge-but-positive values persist 100-year campaigns.
	if req.DeadlineHours > 720 {
		writeJSONError(w, http.StatusBadRequest, "deadline_hours exceeds maximum of 720")
		return
	}

	now := time.Now().UTC()
	c := &ReviewCampaign{
		ID:         uuid.New().String(),
		TenantID:   tenantID,
		Scope:      req.Scope,
		ScopeID:    req.ScopeID,
		ReviewerID: reviewerID.String(),
		Deadline:   now.Add(time.Duration(req.DeadlineHours) * time.Hour),
		Status:     "active",
		CreatedAt:  now,
	}

	if s.campaignRepo != nil {
		if err := s.campaignRepo.Create(r.Context(), c); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
	}

	writeJSON(w, http.StatusCreated, c)
}

// SetCampaignRepo injects a DB-backed campaign store.
func (s *HTTPServer) SetCampaignRepo(repo *CampaignRepo) {
	s.campaignRepo = repo
}

func (s *HTTPServer) SetPolicyMapRepo(repo *policyMapRepo) {
	s.policyMap = repo
}

func (s *HTTPServer) SetPDPRepo(repo *pdpRepo) {
	s.pdpRepo = repo
}

// executeCampaignRevoke executes revoke decisions for each campaign item.
// Iterates items with decision=revoke and calls roleSvc.RevokeRole for each
// (user_id, role_id) pair. The reviewer's own permissions are never touched.
func (s *HTTPServer) executeCampaignRevoke(ctx context.Context, c *ReviewCampaign) {
	if s.roleSvc == nil || c == nil {
		return
	}

	// Get items with decision=revoke from DB.
	var items []*CampaignItem
	if s.campaignRepo != nil {
		var err error
		items, err = s.campaignRepo.ListRevokeItems(ctx, c.ID)
		if err != nil {
			log.Printf("campaign revoke: failed to list items for campaign %s: %v", c.ID, err)
			return
		}
	}

	// If no DB items, fall back to single-user revoke using scope_id as role
	// and reviewer_id as the reviewed user (legacy behavior, will be removed).
	if len(items) == 0 {
		roleID, err := uuid.Parse(c.ScopeID)
		if err != nil {
			return // silently skip — no valid target
		}
		// BUGFIX: The reviewed user should NOT be the reviewer.
		// Without items, we cannot determine the target user, so skip.
		_ = roleID
		return
	}

	// Parse tenant ID once for consistent scope in RevokeRole calls.
	tenantScopeID, _ := uuid.Parse(c.TenantID)

	// Execute revoke for each item.
	for _, item := range items {
		userID, err := uuid.Parse(item.UserID)
		if err != nil {
			log.Printf("campaign revoke: invalid user_id %s: %v", item.UserID, err)
			continue
		}
		roleID, err := uuid.Parse(item.RoleID)
		if err != nil {
			log.Printf("campaign revoke: invalid role_id %s: %v", item.RoleID, err)
			continue
		}

		if err := s.roleSvc.RevokeRole(ctx, userID, roleID, domain.ScopeOrganization, tenantScopeID); err != nil {
			log.Printf("campaign revoke: failed to revoke role %s for user %s: %v",
				item.RoleID, item.UserID, err)
			// Audit: revoke failure.
			s.publishAuditEvent("iga.role.revoke", "failure", "role", roleID, tenantScopeID)
			continue
		}

		// Audit: successful revoke — one event per item.
		s.publishAuditEvent("iga.role.revoke", "success", "role", roleID, tenantScopeID)
		log.Printf("campaign revoke: revoked role %s for user %s (campaign %s)",
			item.RoleID, item.UserID, c.ID)
	}
}

func (s *HTTPServer) listReviewCampaigns(w http.ResponseWriter, r *http.Request) {
	// (#958 R59) gate + fail-closed tenant binding: previously listed with
	// an empty tenant (repo folded it to uuid.Nil) and folded repo errors
	// into fabricated empty 200s (#622/#956 canon).
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}
	status := r.URL.Query().Get("status")

	if s.campaignRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"campaigns": []*ReviewCampaign{}, "count": 0})
		return
	}
	active, err := s.campaignRepo.ListActive(r.Context(), tenantID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load campaigns")
		return
	}
	if status != "" {
		var filtered []*ReviewCampaign
		for _, c := range active {
			if c.Status == status {
				filtered = append(filtered, c)
			}
		}
		active = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"campaigns": active, "count": len(active)})
}

func (s *HTTPServer) submitReviewCampaign(w http.ResponseWriter, r *http.Request, campaignID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Decision string `json:"decision"`
		Notes    string `json:"notes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Decision != "approve" && req.Decision != "revoke" && req.Decision != "modify" {
		writeJSONError(w, http.StatusBadRequest, "decision must be approve, revoke, or modify")
		return
	}

	// SECURITY (R22 P1): Require admin + tenant ownership for campaign submit.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required")
		return
	}
	tid := callerTenant(r)
	var c *ReviewCampaign
	if s.campaignRepo != nil {
		var err error
		c, err = s.campaignRepo.GetByID(r.Context(), campaignID, tid)
		if err != nil || c == nil {
			writeJSONError(w, http.StatusNotFound, "campaign not found")
			return
		}
		if c.TenantID != tid {
			writeJSONError(w, http.StatusNotFound, "campaign not found")
			return
		}
		if c.Status != "active" {
			writeJSONError(w, http.StatusConflict, "campaign already completed")
			return
		}
		if err := s.campaignRepo.Submit(r.Context(), campaignID, tid, req.Decision, req.Notes); err != nil {
			// (#564 R321) the conditional UPDATE matched 0 rows = the
			// campaign completed concurrently; faking a completed 200 and
			// running executeCampaignRevoke on the stale struct double-
			// executes revokes. Honest 409 instead.
			if errors.Is(err, ErrCampaignNotActive) {
				writeJSONError(w, http.StatusConflict, "campaign already completed")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		c.Status = "completed"
		c.Decision = req.Decision
		c.Notes = req.Notes
		now := time.Now().UTC()
		c.SubmittedAt = &now
	} else {
		writeJSONError(w, http.StatusNotFound, "campaign not found")
		return
	}

	// Execute revoke: if decision is "revoke", call roleSvc.RevokeRole.
	if req.Decision == "revoke" && s.roleSvc != nil {
		s.executeCampaignRevoke(r.Context(), c)
	}

	writeJSON(w, http.StatusOK, c)
}
