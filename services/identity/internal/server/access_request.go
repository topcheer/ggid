package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
)

// tenantFromContext extracts the tenant UUID from the request context.
// verifiedUserID derives the acting user from the gateway-set X-User-ID
// header (re-derived from the verified JWT by the proxy director; client
// copies are stripped upstream). Empty or unparseable fails closed (#208).
func verifiedUserID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	raw := strings.TrimSpace(r.Header.Get("X-User-ID"))
	if raw == "" {
		writeJSONError(w, http.StatusForbidden, "missing verified user identity")
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid verified user identity")
		return uuid.Nil, false
	}
	return id, true
}

func tenantFromContext(ctx context.Context) uuid.UUID {
	tc, err := ggidtenant.FromContext(ctx)
	if err != nil || tc == nil {
		return uuid.Nil
	}
	return tc.TenantID
}

// handleAccessRequests routes access request endpoints.
// POST   /api/v1/access-requests              — create request
// GET    /api/v1/access-requests               — list requests (optional ?status=pending)
// POST   /api/v1/access-requests/{id}/approve  — approve
// POST   /api/v1/access-requests/{id}/deny     — deny
func (h *HTTPHandler) handleAccessRequests(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSuffix(r.URL.Path, "/")

	switch {
	case path == "/api/v1/access-requests" && r.Method == http.MethodPost:
		h.createAccessRequest(w, r)
	case path == "/api/v1/access-requests" && r.Method == http.MethodGet:
		h.listAccessRequests(w, r)
	case strings.HasSuffix(path, "/approve") && r.Method == http.MethodPost:
		h.approveAccessRequest(w, r)
	case strings.HasSuffix(path, "/deny") && r.Method == http.MethodPost:
		h.denyAccessRequest(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) createAccessRequest(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	var body struct {
		RequesterID  string `json:"requester_id"`
		ResourceType string `json:"resource_type"`
		ResourceID   string `json:"resource_id"`
		Reason       string `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	requesterID, err := uuid.Parse(body.RequesterID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid requester_id")
		return
	}

	req, err := h.accessRequestSvc.CreateAccessRequest(
		ctx, tenantFromContext(ctx), requesterID,
		domain.ResourceType(body.ResourceType), body.ResourceID, body.Reason,
	)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, req)
}

func (h *HTTPHandler) listAccessRequests(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	status := domain.AccessRequestStatus(r.URL.Query().Get("status"))

	requests, err := h.accessRequestSvc.ListRequests(ctx, tenantFromContext(ctx), status)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if requests == nil {
		requests = []*domain.AccessRequest{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"requests": requests,
		"count":    len(requests),
	})
}

func (h *HTTPHandler) approveAccessRequest(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 6 {
		writeJSONError(w, http.StatusBadRequest, "invalid URL path")
		return
	}
	requestID, err := uuid.Parse(parts[4])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request ID")
		return
	}

	// SECURITY (#208 R81): resolving an access request is an admin decision,
	// and the approver identity must come from the VERIFIED JWT subject
	// (gateway-derived X-User-ID), never from the request body - the old
	// path let any authenticated tenant user forge the approver of record.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	approverID, ok2 := verifiedUserID(w, r)
	if !ok2 {
		return
	}
	// (#642 R49) leg (d) of the #630 quad: tenant:admin must not resolve
	// another tenant's request; platform:admin stays cross-tenant.
	callerTenant, _ := ggidtenant.FromContext(ctx)
	platformWide := sbHasPlatformAdminScope(r.Header.Get("X-Scopes"))

	req, err := h.accessRequestSvc.ApproveAccessRequest(ctx, requestID, approverID, callerTenant.TenantID, platformWide)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, req)
}

func (h *HTTPHandler) denyAccessRequest(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 6 {
		writeJSONError(w, http.StatusBadRequest, "invalid URL path")
		return
	}
	requestID, err := uuid.Parse(parts[4])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request ID")
		return
	}

	// SECURITY (#208 R81): same as approve - admin scope + verified subject.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	approverID, ok2 := verifiedUserID(w, r)
	if !ok2 {
		return
	}
	// (#642 R49) leg (d) of the #630 quad, deny side.
	denyCallerTenant, _ := ggidtenant.FromContext(ctx)
	denyPlatformWide := sbHasPlatformAdminScope(r.Header.Get("X-Scopes"))
	var body struct {
		DenialReason string `json:"denial_reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req, err := h.accessRequestSvc.DenyAccessRequest(ctx, requestID, approverID, body.DenialReason, denyCallerTenant.TenantID, denyPlatformWide)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, req)
}
