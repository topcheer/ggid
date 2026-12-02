package router

import (
	"net/http"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// Pentest 2026-12-02 (second black-box sweep, console.ggid.dev coverage, finding
// S2-1-A / HIGH): the audit service mounts handleEvents at the BARE
// "/api/v1/audit" (services/audit http.go), while every gateway admin list
// carried only "/api/v1/audit/" (trailing slash). A trailing-slash prefix never
// matches the bare path, so IsAdminEndpoint("/api/v1/audit") was false and any
// authenticated low-privilege tenant member could stream tenant-wide audit
// events (user logins, role grants, admin actions) from the public surface.
//
// Same copy-drift class as #941 R52 (/api/v1/compliance) and #761 R497
// (/api/v1/soar): a bare alias escaping a "/"-terminated prefix. This test pins
// the bare alias in all three places the gate consults: defaultAdminPrefixes
// (checkRouteScope), routePermissionResource (dynamic RBAC resource lookup) and
// AdminOnlyPaths (regression-membership list).
func TestCheckRouteScope_BareAuditPath_IsAdminOnly(t *testing.T) {
	low := map[string]any{
		"sub":       "zz-member",
		"tenant_id": "332f0d75-66df-48c5-8bb7-a50dc04e3962",
		"scope":     "openid profile email offline_access",
		"roles":     []string{},
	}
	admin := map[string]any{
		"sub":       "admin",
		"tenant_id": "332f0d75-66df-48c5-8bb7-a50dc04e3962",
		"scope":     "openid profile email tenant:admin",
		"roles":     []string{"Administrator"},
	}

	for _, path := range []string{
		"/api/v1/audit",  // bare alias (the finding)
		"/api/v1/audit/", // trailing-slash form
		"/api/v1/audit/events",
	} {
		if rec := checkScopeRequest(t, path, low); rec.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403 for empty-roles member, got %d", path, rec.Code)
		}
		if rec := checkScopeRequest(t, path, admin); rec.Code == http.StatusForbidden {
			t.Errorf("%s: tenant:admin must still be admitted, got 403", path)
		}
		if !middleware.IsAdminEndpoint(path) {
			t.Errorf("%s: must be an admin endpoint (defaultAdminPrefixes)", path)
		}
		if !isAdminOnlyPath(path) {
			t.Errorf("%s: must be in AdminOnlyPaths", path)
		}
	}

	// Dynamic RBAC resource lookup must resolve the bare alias to "audit" so
	// permission-based admission (audit:read) works exactly like the sub-paths.
	if !middleware.HasPermissionForRoute("/api/v1/audit", http.MethodGet, []string{"audit:read"}) {
		t.Error("/api/v1/audit: audit:read permission must grant the bare alias")
	}
	if middleware.HasPermissionForRoute("/api/v1/audit", http.MethodGet, nil) {
		t.Error("/api/v1/audit: no permissions must not grant the bare alias")
	}

	// Negative control: an anchored match must NOT bleed into sibling prefixes.
	for _, path := range []string{"/api/v1/auditx", "/api/v1/audit-healthz"} {
		if middleware.IsAdminEndpoint(path) {
			t.Errorf("%s: anchored admin prefix must not match sibling prefix", path)
		}
	}
}
