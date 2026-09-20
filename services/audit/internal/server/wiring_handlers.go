package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
)

// GET /api/v1/audit/risk-score?user_id=X&device=...&ip=...&country=...
func (s *HTTPServer) handleRiskScore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	userID := r.URL.Query().Get("user_id")
	if userID == "" {
		writeJSONError(w, http.StatusBadRequest, "user_id required")
		return
	}
	engine := service.NewRiskEngine()
	score := engine.Evaluate(
		r.URL.Query().Get("user_id"),
		r.URL.Query().Get("device"),
		r.URL.Query().Get("ip"),
		r.URL.Query().Get("country"),
	)
	writeJSON(w, http.StatusOK, score)
}

// accessReviewTenantID extracts the tenant ID from the X-Tenant-ID header.
// (#sa-199 R268) Fail-closed like compliance_dashboard (R38): a missing/bogus
// header previously produced uuid.Nil, and every access-review read/write then
// silently targeted the NIL tenant scope instead of rejecting the request.
func accessReviewTenantID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil || id == uuid.Nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return uuid.Nil, false
	}
	return id, true
}

// POST /api/v1/audit/access-reviews — create a pending access review
// GET  /api/v1/audit/access-reviews — list reviews (filtered by status, optionally manager_id)
func (s *HTTPServer) handleAccessReviews(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := accessReviewTenantID(w, r)
	if !ok {
		return
	}
	repo := service.NewAccessReviewRepo(s.pool)

	switch r.Method {
	case http.MethodPost:
		var req struct {
			ManagerID string   `json:"manager_id"`
			UserID    string   `json:"user_id"`
			Roles     []string `json:"roles"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.UserID == "" {
			writeJSONError(w, http.StatusBadRequest, "user_id required")
			return
		}
		// (#946 R54) bound the roles payload (mirror the compliance-schedule
		// recipients canon :112-121): unbounded text[] bloats the table and
		// every ListPending row carries the full array back (response
		// amplification).
		if len(req.Roles) > 100 {
			writeJSONError(w, http.StatusBadRequest, "roles exceeds 100 entries")
			return
		}
		for _, role := range req.Roles {
			if len(role) > 254 {
				writeJSONError(w, http.StatusBadRequest, "role exceeds 254 characters")
				return
			}
		}
		// Default manager_id to the JWT subject if not provided.
		// (#981 R66) a missing/garbage header used to fall through as
		// uuid.Nil — the row landed with a zero-uuid manager and became
		// invisible to every manager-filtered ListPending query (orphan
		// attribution; the gateway also strips X-User-ID for m2m/API-key
		// callers). Mirror the policy canon (#948 R55): both sources empty
		// -> honest 400.
		managerID := parseUUID(req.ManagerID)
		if managerID == uuid.Nil {
			managerID, _ = uuid.Parse(r.Header.Get("X-User-ID"))
		}
		if managerID == uuid.Nil {
			writeJSONError(w, http.StatusBadRequest, "manager identity (manager_id or X-User-ID) required")
			return
		}
		review, err := repo.Create(r.Context(), tenantID, managerID, parseUUID(req.UserID), req.Roles)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusCreated, review)

	case http.MethodGet:
		status := r.URL.Query().Get("status")
		managerID := parseUUID(r.URL.Query().Get("manager_id"))
		reviews, err := repo.ListPending(r.Context(), tenantID, managerID, status)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"reviews": reviews})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// POST /api/v1/audit/access-reviews/{id}/decision — submit approve/revoke decision
// Also handles legacy path /api/v1/audit/access-reviews/pending for backward compat.
func (s *HTTPServer) handleAccessReviewDecision(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tenantID, ok := accessReviewTenantID(w, r)
	if !ok {
		return
	}

	var req struct {
		ReviewID string `json:"review_id"`
		Decision string `json:"decision"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.ReviewID == "" {
		writeJSONError(w, http.StatusBadRequest, "review_id required")
		return
	}
	// (#946 R54) decision whitelist: SubmitDecision's SQL folds ANY string
	// into the ELSE branch ('revoked') and persists it verbatim - a typo'd
	// "Approve" silently revoked access and polluted the audit trail.
	switch req.Decision {
	case "approve", "revoke":
	default:
		writeJSONError(w, http.StatusBadRequest, "decision must be approve|revoke")
		return
	}

	// Also check path parameter: /api/v1/audit/access-reviews/{id}/decision
	reviewID := parseUUID(req.ReviewID)
	if pathID := extractReviewIDFromPath(r.URL.Path); pathID != uuid.Nil {
		reviewID = pathID
	}

	repo := service.NewAccessReviewRepo(s.pool)
	result, err := repo.SubmitDecision(r.Context(), tenantID, reviewID, req.Decision)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad request")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// extractReviewIDFromPath parses the review ID from a path like
// /api/v1/audit/access-reviews/{id}/decision.
func extractReviewIDFromPath(path string) uuid.UUID {
	// Expected pattern: .../access-reviews/{uuid}/decision
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for i, p := range parts {
		if p == "access-reviews" && i+2 < len(parts) && parts[i+2] == "decision" {
			id, _ := uuid.Parse(parts[i+1])
			return id
		}
	}
	return uuid.Nil
}

// handlePendingReviews is kept for backward compatibility — delegates to decision handler.
func (s *HTTPServer) handlePendingReviews(w http.ResponseWriter, r *http.Request) {
	s.handleAccessReviewDecision(w, r)
}

func parseUUID(s string) uuid.UUID {
	id, _ := uuid.Parse(s)
	return id
}
