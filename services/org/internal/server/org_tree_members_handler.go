package httpserver

import (
	"net/http"

	"github.com/google/uuid"
)

// GET /api/v1/orgs/tree-with-members?org_id=<uuid>&include_members=true
// Returns org tree with member_count, active_users, pending_invites per node.
// Note: /api/v1/orgs/{id}/tree already exists but without member counts.
// This handler adds member count support. (#699 R69) nodes reuse orgToJSON
// so the org entity serializes identically across all faces.
func (s *HTTPServer) handleOrgTreeWithMembers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: fail-closed tenant check
	tid, ok := s.requireTenant(w, r)
	if !ok {
		return
	}

	// Extract org ID from path
	orgIDStr := r.URL.Query().Get("org_id")
	if orgIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "org_id is required")
		return
	}
	orgID, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}

	// SECURITY: verify org belongs to caller's tenant
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	includeMembers := r.URL.Query().Get("include_members") == "true"

	// Get sub-tree
	subTree, err := s.orgSvc.GetSubTree(r.Context(), tid, orgID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load org tree")
		return
	}

	// Build response with member counts
	nodes := make([]map[string]any, 0, len(subTree))
	for _, o := range subTree {
		// (#699 R69) orgToJSON: same entity, same shape - the previous
		// hand-rolled map omitted tenant_id and forced parent_id:null for
		// roots (sibling faces omit the key), contradicting /orgs/{id}/tree.
		node := orgToJSON(o)
		if includeMembers {
			// Best-effort member counts from metadata
			mc := 0
			active := 0
			pending := 0
			if o.Metadata != nil {
				if v, ok := o.Metadata["member_count"].(float64); ok {
					mc = int(v)
				}
				if v, ok := o.Metadata["active_users"].(float64); ok {
					active = int(v)
				}
				if v, ok := o.Metadata["pending_invites"].(float64); ok {
					pending = int(v)
				}
			}
			node["member_count"] = mc
			node["active_users"] = active
			node["pending_invites"] = pending
		}
		nodes = append(nodes, node)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"organization_id": orgIDStr,
		"include_members": includeMembers,
		"tree":            nodes,
		"total_nodes":     len(nodes),
	})
}

// tenantPtr returns the caller tenant as a pointer for repo read pins
// (#573 E1 R328 batch-2); nil-never, Nil uuid = unpinned validation load.
func (s *HTTPServer) tenantPtr(r *http.Request) *uuid.UUID {
	t := s.getTenantID(r)
	return &t
}

func (s *HTTPServer) getTenantID(r *http.Request) uuid.UUID {
	idStr := r.Header.Get("X-Tenant-ID")
	if idStr == "" {
		return uuid.Nil
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// requireTenant extracts the tenant ID from the request (fail-closed).
// Returns uuid.Nil and writes a 403 error if the X-Tenant-ID header is
// missing or invalid. Use this instead of getTenantID when the operation
// MUST be tenant-scoped.
func (s *HTTPServer) requireTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	tid := s.getTenantID(r)
	if tid == uuid.Nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return uuid.Nil, false
	}
	return tid, true
}

// checkOrgOwnership verifies that orgID belongs to the caller's tenant.
// Fail-closed: rejects if tenant header is missing. Returns true if
// ownership is verified, false (and writes error) otherwise.
func (s *HTTPServer) checkOrgOwnership(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) bool {
	tid, ok := s.requireTenant(w, r)
	if !ok {
		return false
	}
	org, err := s.orgSvc.Get(r.Context(), orgID, s.tenantPtr(r))
	if err != nil || org.TenantID != tid {
		writeJSONError(w, http.StatusNotFound, "organization not found")
		return false
	}
	return true
}
