package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// roleRequest represents a self-service role access request.
type roleRequest struct {
	ID            string           `json:"id"`
	UserID        string           `json:"user_id"`
	RoleID        string           `json:"role_id"`
	TenantID      string           `json:"tenant_id"`
	Reason        string           `json:"reason"`
	Duration      string           `json:"duration,omitempty"` // e.g. "8h", "7d", "permanent"
	Status        string           `json:"status"`             // pending, approved, rejected, expired
	RequestedAt   string           `json:"requested_at"`
	ReviewedBy    string           `json:"reviewed_by,omitempty"`
	ReviewedAt    string           `json:"reviewed_at,omitempty"`
	ReviewComment string           `json:"review_comment,omitempty"`
	ApprovalChain []map[string]any `json:"approval_chain,omitempty"`
}

var roleRequestStore = struct {
	sync.RWMutex
	requests map[string]*roleRequest
}{requests: make(map[string]*roleRequest)}

// maxRoleRequests (#631 R45) hard cap for the in-memory store.
const maxRoleRequests = 10000

// POST   /api/v1/policies/role-requests — create a self-service role request
// GET    /api/v1/policies/role-requests — list requests (filter by user_id, status, tenant_id)
// POST   /api/v1/policies/role-requests/{id}/approve — approve a request
// POST   /api/v1/policies/role-requests/{id}/reject — reject a request
func (s *HTTPServer) handleRoleRequests(w http.ResponseWriter, r *http.Request) {
	// Check for sub-paths: /{id}/approve or /{id}/reject
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/role-requests")
	path = strings.TrimPrefix(path, "/")

	if path != "" {
		parts := strings.SplitN(path, "/", 2)
		reqID := parts[0]
		if len(parts) == 2 && parts[1] == "approve" {
			s.approveRoleRequest(w, r, reqID)
			return
		}
		if len(parts) == 2 && parts[1] == "reject" {
			s.rejectRoleRequest(w, r, reqID)
			return
		}
	}

	switch r.Method {
	case http.MethodPost:
		s.createRoleRequest(w, r)
	case http.MethodGet:
		s.listRoleRequests(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) createRoleRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID   string `json:"user_id"`
		RoleID   string `json:"role_id"`
		TenantID string `json:"tenant_id"`
		Reason   string `json:"reason"`
		Duration string `json:"duration"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.UserID == "" || req.RoleID == "" {
		writeJSONError(w, http.StatusBadRequest, "user_id and role_id are required")
		return
	}
	if _, err := uuid.Parse(req.UserID); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	rr := &roleRequest{
		ID:          uuid.New().String(),
		UserID:      req.UserID,
		RoleID:      req.RoleID,
		TenantID:    req.TenantID,
		Reason:      req.Reason,
		Duration:    req.Duration,
		Status:      "pending",
		RequestedAt: time.Now().UTC().Format(time.RFC3339),
		ApprovalChain: []map[string]any{
			{"step": 1, "approver_type": "manager", "status": "pending"},
			{"step": 2, "approver_type": "security_admin", "status": "pending"},
		},
	}

	roleRequestStore.Lock()
	// (#631 R45) the store grew without bound: POSTs appended forever, and
	// approve/reject only flipped Status - nothing was ever deleted and
	// there was no cap. Sweep terminal (approved/rejected/expired) records
	// older than 30 days on every insert and enforce a hard cap.
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	for id, old := range roleRequestStore.requests {
		if old.Status != "pending" && old.ReviewedAt != "" && old.ReviewedAt < cutoff {
			delete(roleRequestStore.requests, id)
		}
	}
	if len(roleRequestStore.requests) >= maxRoleRequests {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusServiceUnavailable, "role request store full")
		return
	}
	roleRequestStore.requests[rr.ID] = rr
	roleRequestStore.Unlock()

	writeJSON(w, http.StatusCreated, rr)
}

func (s *HTTPServer) listRoleRequests(w http.ResponseWriter, r *http.Request) {
	userFilter := r.URL.Query().Get("user_id")
	statusFilter := r.URL.Query().Get("status")
	// (#630 R45) the list had NO tenant predicate: any authenticated member
	// of any tenant could enumerate every tenant's role requests (user ids,
	// role ids, justification, approval chains). The doc comment promised
	// "filter by tenant_id" - it never existed. Mirror rbac_handler canon:
	// caller tenant from the verified header; platform:admin sees all.
	tenantFilter := callerTenant(r)
	platformWide := isPlatformAdminHeader(r)

	roleRequestStore.RLock()
	// (#638 R47) shared *roleRequest pointers escaped the RLock and were
	// encoded after release while approve/reject mutate the same structs
	// under the write lock - torn JSON / data race. Copy into value DTOs.
	result := []roleRequest{}
	for _, rr := range roleRequestStore.requests {
		if !platformWide && rr.TenantID != tenantFilter {
			continue
		}
		if userFilter != "" && rr.UserID != userFilter {
			continue
		}
		if statusFilter != "" && rr.Status != statusFilter {
			continue
		}
		cp := *rr
		if rr.ApprovalChain != nil {
			cp.ApprovalChain = make([]map[string]any, len(rr.ApprovalChain))
			for i, step := range rr.ApprovalChain {
				m := make(map[string]any, len(step))
				for k, v := range step {
					m[k] = v
				}
				cp.ApprovalChain[i] = m
			}
		}
		result = append(result, cp)
	}
	roleRequestStore.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"requests": result,
		"total":    len(result),
	})
}

func (s *HTTPServer) approveRoleRequest(w http.ResponseWriter, r *http.Request, reqID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#630 R45) approve had NO gate at all while sibling handlers
	// (review_exemption #589) require hasAdminScopeAny - any authenticated
	// user could flip any tenant's pending request to approved with a
	// self-reported approver_id as the governance record.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// (#630 R45) reviewer identity is the gateway-verified user, never a
	// body self-report (#589 canon).
	approver := r.Header.Get("X-User-ID")
	if approver == "" {
		writeJSONError(w, http.StatusForbidden, "user context required")
		return
	}

	var body struct {
		Comment string `json:"comment"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	roleRequestStore.Lock()
	rr, exists := roleRequestStore.requests[reqID]
	if !exists {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusNotFound, "role request not found")
		return
	}
	if rr.Status != "pending" {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("request already %s", rr.Status))
		return
	}
	// (#630 R45) tenant:admin may only decide their own tenant's requests;
	// platform:admin is exempt.
	if !isPlatformAdminHeader(r) && rr.TenantID != callerTenant(r) {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusNotFound, "role request not found")
		return
	}
	// (#480(A) R273) approve flipped status with no role-existence check -
	// approved records referencing ghost role_ids surface in the list as a
	// compliance-record hallucination. (#632 R45) the check materialized up
	// to 1000 full roles INSIDE the global lock (and misjudged 404 past
	// 1000 roles); the GetRole point query does it in one round-trip.
	if rid, uerr := uuid.Parse(rr.RoleID); uerr == nil && s.roleSvc != nil {
		if _, gerr := s.roleSvc.GetRole(r.Context(), rid); gerr != nil {
			roleRequestStore.Unlock()
			writeJSONError(w, http.StatusNotFound, "role not found")
			return
		}
	}
	rr.Status = "approved"
	rr.ReviewedBy = approver
	rr.ReviewedAt = time.Now().UTC().Format(time.RFC3339)
	rr.ReviewComment = body.Comment
	// Update approval chain
	for i := range rr.ApprovalChain {
		rr.ApprovalChain[i]["status"] = "approved"
		rr.ApprovalChain[i]["approved_by"] = approver
	}
	roleRequestStore.Unlock()

	writeJSON(w, http.StatusOK, rr)
}

func (s *HTTPServer) rejectRoleRequest(w http.ResponseWriter, r *http.Request, reqID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#630 R45) same gates as approve: admin scope + verified reviewer +
	// tenant ownership (was: any authenticated user, self-reported id,
	// any tenant).
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	approver := r.Header.Get("X-User-ID")
	if approver == "" {
		writeJSONError(w, http.StatusForbidden, "user context required")
		return
	}

	var body struct {
		Comment string `json:"comment"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	roleRequestStore.Lock()
	rr, exists := roleRequestStore.requests[reqID]
	if !exists {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusNotFound, "role request not found")
		return
	}
	if rr.Status != "pending" {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("request already %s", rr.Status))
		return
	}
	if !isPlatformAdminHeader(r) && rr.TenantID != callerTenant(r) {
		roleRequestStore.Unlock()
		writeJSONError(w, http.StatusNotFound, "role request not found")
		return
	}
	rr.Status = "rejected"
	rr.ReviewedBy = approver
	rr.ReviewedAt = time.Now().UTC().Format(time.RFC3339)
	rr.ReviewComment = body.Comment
	for i := range rr.ApprovalChain {
		rr.ApprovalChain[i]["status"] = "rejected"
	}
	roleRequestStore.Unlock()

	writeJSON(w, http.StatusOK, rr)
}
