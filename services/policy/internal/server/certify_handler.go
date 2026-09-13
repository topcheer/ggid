package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type Certification struct {
	ID         string    `json:"id"`
	ResourceID string    `json:"resource_id"`
	Status     string    `json:"status"`
	Reviewer   string    `json:"reviewer"`
	Decision   string    `json:"decision"`
	Comment    string    `json:"comment"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *HTTPServer) handleCertify(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R21 P1): Require admin + tenant context.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required")
		return
	}
	tid := callerTenant(r)
	switch r.Method {
	case http.MethodPost:
		var req struct {
			ResourceID string `json:"resource_id"`
			Reviewer   string `json:"reviewer"`
			Decision   string `json:"decision"`
			Comment    string `json:"comment"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#606 R36) decision is free text persisted + echoed back - the
		// #561 F5 access-review-config enum canon applies to reviewer
		// decisions too. Comment capped (no unbounded text into the store).
		switch req.Decision {
		case "approve", "revoke", "exempt", "":
		default:
			writeJSONError(w, http.StatusBadRequest, "decision must be approve|revoke|exempt")
			return
		}
		if len(req.Comment) > 2000 {
			writeJSONError(w, http.StatusBadRequest, "comment too long (max 2000)")
			return
		}
		cert := &Certification{
			ID: uuid.New().String(), ResourceID: req.ResourceID, Status: "certified",
			Reviewer: r.Header.Get("X-User-ID"), Decision: req.Decision, Comment: req.Comment,
			CreatedAt: time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_certifications", cert.ID, map[string]any{
				"tenant_id": tid, "resource_id": cert.ResourceID, "status": cert.Status,
				"reviewer": cert.Reviewer, "decision": cert.Decision, "comment": cert.Comment,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, cert)
	case http.MethodGet:
		var result []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_certifications")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			for _, row := range rows {
				if pmGetString(row, "tenant_id") == tid {
					result = append(result, row)
				}
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"certifications": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
