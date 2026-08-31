package router

// (#131 R54) Regression: /api/v1/dashboard must be admin-gated on its
// ORIGINAL path. Previously it sat in publicPaths (which also feeds
// SetRBACExemptPrefixes - skipping RequireAdminScope entirely) while
// AdminOnlyPaths only listed the post-rewrite form, so any authenticated
// user could read tenant-wide admin aggregates.

import (
	"strings"
	"testing"
)

func isAdminOnlyPath(path string) bool {
	for _, prefix := range AdminOnlyPaths {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func TestDashboardStats_IsAdminOnly_NotPublic(t *testing.T) {
	if !isAdminOnlyPath("/api/v1/dashboard") {
		t.Error("/api/v1/dashboard must be in AdminOnlyPaths - checkRouteScope gates on this list (#131)")
	}
	if !isAdminOnlyPath("/api/v1/dashboard/stats") {
		t.Error("/api/v1/dashboard/stats must be admin-gated via prefix match (#131)")
	}
	for _, pp := range publicPaths {
		if pp == "/api/v1/dashboard" {
			t.Error("/api/v1/dashboard must NOT be a public path - publicPaths also seeds the RBAC exemption list (#131)")
		}
	}
	// the rewritten form stays gated too
	if !isAdminOnlyPath("/api/v1/identity/dashboard") {
		t.Error("post-rewrite /api/v1/identity/dashboard must remain gated")
	}
}

// (#131) sibling rewrites keep their original-path gates.
func TestRewrittenAdminPaths_StillGated(t *testing.T) {
	for _, p := range []string{"/api/v1/access-reviews", "/api/v1/activity", "/api/v1/exports"} {
		if !isAdminOnlyPath(p) {
			t.Errorf("%s must remain in AdminOnlyPaths", p)
		}
	}
}
