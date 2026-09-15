package httpserver

import (
	"net/http"
)

// (#708 R72) TenantMigrationResult removed with the fabricated response:
// no migration primitive exists in the org service, the face is an honest 501.

func (s *HTTPServer) handleTenantMigrate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// SECURITY: cross-tenant migration is platform-admin only. X-Scopes is
	// stripped and re-derived by the gateway from verified JWT claims.
	if !hasScope(r.Header.Get("X-Scopes"), "platform:admin") {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	// (#708 R72) this face previously returned fabricated migration results:
	// hardcoded AffectedRecords (450/32/18/25), status "queued" and
	// rollback_available:true for a migration queue that does not exist. No
	// tenant-migration primitive exists anywhere in the org service
	// (verified: tenantSvc exposes Suspend/Activate only). Honest 501 per the
	// fake-API canon; openapi.yaml entry updated in sync.
	writeJSONError(w, http.StatusNotImplemented, "tenant migration is not implemented")
}
