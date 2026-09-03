package server

import (
	"net/http"
)

// POST /api/v1/oauth/consent/admin-override
//
// (#257 R104) HONEST 501: this endpoint previously accepted a self-asserted
// admin_id from the body (no X-Tenant-ID/X-User-ID gate, unlike every
// sibling admin route), wrote a tenant-unbound record into
// oauth_consent_overrides ignoring the Store error, and unconditionally
// returned 200 {"status":"applied"} - while NOTHING consumes the table, so
// no override was ever actually applied. The path sits outside the gateway
// admin prefixes, which made it reachable by any authenticated user. Until
// a real consent-engine consumer exists, the honest contract is 501 (same
// precedent as deprovision_schedule_handler and the #53 fabricated-stub
// family: a fake success response is worse than no endpoint).
func handleConsentAdminOverride(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"status":  "not_implemented",
		"error":   "consent admin override is not implemented",
		"message": "no consumer reads oauth_consent_overrides; the endpoint previously fabricated an 'applied' response without any effect",
	})
}
