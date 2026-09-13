package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AccessRequest represents a user's request for elevated access.
type AccessRequest struct {
	ID            string     `json:"id"`
	TenantID      string     `json:"tenant_id"`
	RequesterID   string     `json:"requester_id"`
	RoleID        string     `json:"role_id"`
	Justification string     `json:"justification"`
	Status        string     `json:"status"`
	ApproverID    string     `json:"approver_id,omitempty"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
	ReviewNote    string     `json:"review_note,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     time.Time  `json:"expires_at"`
}

func (s *HTTPServer) handleAccessRequests(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/access-requests")

	if path == "" || path == "/" {
		switch r.Method {
		case http.MethodPost:
			s.createAccessRequest(w, r)
		case http.MethodGet:
			s.listAccessRequests(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	reqID := parts[0]

	if len(parts) == 1 {
		if r.Method == http.MethodGet {
			if s.policyMap != nil {
				ar, _ := s.policyMap.Get(r.Context(), "access_requests_store", reqID)
				if ar != nil {
					if pmGetString(ar, "tenant_id") != callerTenant(r) {
						writeJSONError(w, http.StatusNotFound, "access request not found")
						return
					}
					writeJSON(w, http.StatusOK, ar)
					return
				}
			}
			writeJSONError(w, http.StatusNotFound, "access request not found")
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if len(parts) == 2 {
		switch parts[1] {
		case "approve":
			s.reviewAccessRequest(w, r, reqID, "approved")
			return
		case "reject":
			s.reviewAccessRequest(w, r, reqID, "rejected")
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *HTTPServer) handleAccessRequestsPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}
	var result []map[string]any
	if s.policyMap != nil {
		rows, err := s.policyMap.List(r.Context(), "access_requests_store")
		if err != nil {
			// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load records")
			return
		}
		for _, row := range rows {
			if pmGetString(row, "status") != "pending" {
				continue
			}
			if tenantID != "" && pmGetString(row, "tenant_id") != tenantID {
				continue
			}
			result = append(result, row)
		}
	}
	if result == nil {
		result = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": result, "count": len(result)})
}

func (s *HTTPServer) createAccessRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID      string `json:"tenant_id"`
		RequesterID   string `json:"requester_id"`
		RoleID        string `json:"role_id"`
		Justification string `json:"justification"`
		ExpiryHours   int    `json:"expiry_hours"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.RequesterID == "" {
		writeJSONError(w, http.StatusBadRequest, "requester_id is required")
		return
	}
	if req.RoleID == "" {
		writeJSONError(w, http.StatusBadRequest, "role_id is required")
		return
	}
	if req.ExpiryHours <= 0 {
		req.ExpiryHours = 72
	}
	// (#471 R264) same fix family as delegated_admin (#88 R39): the old
	// code accepted unbounded expiry (876000h = 100y role grants).
	if req.ExpiryHours > 720 {
		writeJSONError(w, http.StatusBadRequest, "expiry_hours too large (max 720)")
		return
	}
	now := time.Now().UTC()
	ar := &AccessRequest{
		ID: uuid.New().String(), TenantID: callerTenant(r), RequesterID: req.RequesterID,
		RoleID: req.RoleID, Justification: req.Justification, Status: "pending",
		CreatedAt: now, ExpiresAt: now.Add(time.Duration(req.ExpiryHours) * time.Hour),
	}
	if s.policyMap != nil {
		storeErr := s.policyMap.Store(r.Context(), "access_requests_store", ar.ID, map[string]any{
			"tenant_id": ar.TenantID, "requester_id": ar.RequesterID, "role_id": ar.RoleID,
			"justification": ar.Justification, "status": ar.Status,
			"created_at": ar.CreatedAt, "expires_at": ar.ExpiresAt,
		})
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusCreated, ar)
}

func (s *HTTPServer) listAccessRequests(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	requesterID := r.URL.Query().Get("requester_id")
	tenantID, tok := requireTenantHeader(w, r)
	if !tok {
		return
	}
	var result []map[string]any
	if s.policyMap != nil {
		rows, err := s.policyMap.List(r.Context(), "access_requests_store")
		if err != nil {
			// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load records")
			return
		}
		for _, row := range rows {
			if status != "" && pmGetString(row, "status") != status {
				continue
			}
			if requesterID != "" && pmGetString(row, "requester_id") != requesterID {
				continue
			}
			if tenantID != "" && pmGetString(row, "tenant_id") != tenantID {
				continue
			}
			result = append(result, row)
		}
	}
	if result == nil {
		result = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": result, "count": len(result)})
}

func (s *HTTPServer) reviewAccessRequest(w http.ResponseWriter, r *http.Request, reqID, decision string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// SECURITY (R21 P1): Require admin + tenant ownership.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required")
		return
	}
	tid := callerTenant(r)
	var req struct {
		ApproverID string `json:"approver_id"`
		Note       string `json:"review_note"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if s.policyMap != nil {
		existing, _ := s.policyMap.Get(r.Context(), "access_requests_store", reqID)
		if existing == nil {
			writeJSONError(w, http.StatusNotFound, "access request not found")
			return
		}
		if pmGetString(existing, "tenant_id") != tid {
			writeJSONError(w, http.StatusNotFound, "access request not found")
			return
		}
		existing["status"] = decision
		existing["approver_id"] = r.Header.Get("X-User-ID")
		existing["review_note"] = req.Note
		existing["reviewed_at"] = time.Now().UTC()
		storeErr := s.policyMap.Store(r.Context(), "access_requests_store", reqID, existing)
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": decision, "id": reqID})
}
