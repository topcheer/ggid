package server

// (#87 R39) Regression: the secret-broker surface mints signed ztb_
// credentials and lists all tenant grant credentials - every route through
// handleSecretBroker must require tenant:admin|platform:admin from the
// gateway-injected X-Scopes header.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecretBroker_RequiresAdminScope(t *testing.T) {
	h := &HTTPHandler{}

	cases := []struct {
		name   string
		scopes string
	}{
		{"no scopes header", ""},
		{"ordinary user scopes", "users:read,audit:read"},
		{"wrong admin-ish scope", "tenant:viewer,platform:viewer"},
	}
	for _, tc := range cases {
		for _, path := range []string{
			"/api/v1/identity/secret-broker/targets",
			"/api/v1/identity/secret-broker/targets/00000000-0000-0000-0000-000000000001",
			"/api/v1/identity/secret-broker/broker",
			"/api/v1/identity/secret-broker/active",
			"/api/v1/identity/secret-broker/revoke",
		} {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			if tc.scopes != "" {
				req.Header.Set("X-Scopes", tc.scopes)
			}
			rr := httptest.NewRecorder()
			h.handleSecretBroker(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("%s on %s: got %d want 403 (#87)", tc.name, path, rr.Code)
			}
		}
	}

	// Admin scopes pass the gate (tenant:admin and platform:admin) - the
	// request proceeds into dispatch (405/404/200 depending on method/path,
	// never 403).
	for _, scopes := range []string{"tenant:admin", "platform:admin", "users:read,tenant:admin"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/secret-broker/active", nil)
		req.Header.Set("X-Scopes", scopes)
		rr := httptest.NewRecorder()
		h.handleSecretBroker(rr, req)
		if rr.Code == http.StatusForbidden {
			t.Fatalf("admin scope %q blocked at the gate (#87)", scopes)
		}
	}
}
