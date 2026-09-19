package httpserver

import (
	"net/http"
)

// GET /api/v1/audit/isolation-check
//
// (#912 R43) The old body fed an EMPTY ListFilter into svc.ListEvents:
// TenantID=uuid.Nil means the service ALWAYS returned InvalidArgument, the
// check body never ran, and the endpoint answered a perpetual
// status:"pass" plus a hardcoded "rls_enabled": true - a tenant-isolation
// security control that structurally could not fail. Even with a filter,
// per-event tenant bucketing over a single-tenant-scoped list can never
// observe a cross-tenant leak; a real check needs repo-level unscoped
// enumeration (per-tenant walk). Honest 501 until that exists (#53 canon).
func (s *HTTPServer) handleIsolationCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "cross-tenant isolation check is not implemented")
}
