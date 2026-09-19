package server

// (#114/#115 R48) Regression: SD-JWT issue and bulk-import/import-async
// creation require an admin scope - previously any authenticated user could
// mint platform-HMAC-signed SD-JWTs with arbitrary subjects/claims, or
// import up to 10k accounts with attacker-known password hashes.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSDJWTAndBulkImport_AdminGate(t *testing.T) {
	h := &HTTPHandler{}

	cases := []struct {
		name string
		path string
		body string
		call func(http.ResponseWriter, *http.Request)
	}{
		{"sdjwt-issue", "/api/v1/identity/sd-jwt/issue",
			`{"subject":"victim","claims":{"role":"admin"}}`,
			h.handleSDJWTIssue},
		{"bulk-import", "/api/v1/identity/users/bulk-import",
			`{"users":[]}`,
			h.handleBulkImport},
		{"import-async", "/api/v1/identity/users/import-async/create",
			`{"users":[]}`,
			h.handleImportAsync},
		// (#908 R40) sync-rbac writes ReBAC tuples (once the policy-service
		// leg lands) - same privilege primitive as tuples, must be gated.
		{"rebac-sync", "/api/v1/identity/rebac/sync-rbac",
			`{}`,
			h.handleReBACSyncRBAC},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		rr := httptest.NewRecorder()
		tc.call(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s without admin scope: got %d want 403", tc.name, rr.Code)
		}
	}
}
