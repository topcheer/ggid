package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#439 R228) substring-shaped scope values must NOT satisfy platform gates,
// and comma-formatted multi-scope headers must.
func TestScopePredicates_ExactToken(t *testing.T) {
	h := &HTTPHandler{}

	// 1. "notplatform:admin" must be rejected by the platform-only gate
	// (previously the decorative comma-wrap still substring-matched).
	req := httptest.NewRequest(http.MethodPut, "/api/v1/account-linking/config", nil)
	req.Header.Set("X-Scopes", "notplatform:admin")
	w := httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("notplatform:admin PUT: got %d want 403 (#439)", w.Code)
	}

	// 2. comma-formatted multi-scope with platform:admin must PASS the
	// platform gate.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/account-linking/config", nil)
	req.Header.Set("X-Scopes", "users:read,platform:admin,audit:read")
	w = httptest.NewRecorder()
	h.handleAccountLinkingConfig(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatalf("comma-list platform:admin PUT: 403 - must pass (#439)")
	}

	// 3. hasPlatformAdminScope: whitespace-split regression - comma list passes.
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Scopes", "platform:admin,tenant:admin")
	if !hasPlatformAdminScope(r) {
		t.Fatalf("comma-formatted platform:admin must satisfy hasPlatformAdminScope (#439)")
	}
	r2 := httptest.NewRequest(http.MethodGet, "/x", nil)
	r2.Header.Set("X-Scopes", "xplatform:admin")
	if hasPlatformAdminScope(r2) {
		t.Fatalf("xplatform:admin must NOT satisfy hasPlatformAdminScope (#439)")
	}

	// 4. user_alias: substring no longer accepted.
	r3 := httptest.NewRequest(http.MethodGet, "/x", nil)
	r3.Header.Set("X-Scopes", "notplatform:admin")
	if sbHasAdminScope(r3.Header.Get("X-Scopes")) {
		t.Fatalf("notplatform:admin must NOT satisfy sbHasAdminScope (#439)")
	}
}
