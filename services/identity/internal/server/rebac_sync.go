package server

import (
	"net/http"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

// handleReBACSyncRBAC syncs existing RBAC role assignments into ReBAC tuples.
// For each (user, role): tuple(role, role_id, member, user:{user_id})
//
// POST /api/v1/identity/rebac/sync-rbac
func (h *HTTPHandler) handleReBACSyncRBAC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY (#908 R40): RBAC→ReBAC sync writes authorization tuples -
	// the same privilege primitive as the tuple write/delete gate (#207
	// R81, rebac_handler.go). The stub has no write path yet, but the
	// gate must land before the policy-service integration does.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// Tenant gate stays ahead of the 501 so the tenant-less leg keeps its
	// 400 contract (same shape as the #999 auto-tag precedent).
	if _, err := ggidtenant.FromContext(r.Context()); err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	// (#1000 R77) fabricated-output family round 4: this stub used to
	// answer 200 with a success-shaped zero result ({synced_count:0}) and a
	// nil-repo leg answering a DIFFERENT envelope ({relations:[],count:0}),
	// both implying a healthy sync that never ran - no role-sync engine
	// exists (only the tuple CRUD primitives in rebac_handler.go). The
	// KB-321 graceful-degradation call is superseded by the #999
	// honest-501 canon for fabricated success semantics. The #908 R40
	// admin gate above stays ahead of the 501 so the gate lands before
	// the future policy-service integration does.
	writeJSONError(w, http.StatusNotImplemented, "ReBAC RBAC sync is not implemented: requires policy-service integration (see issue #1000); tuple CRUD primitives are live under /api/v1/identity/rebac")
}
