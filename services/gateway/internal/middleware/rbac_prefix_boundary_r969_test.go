package middleware

import (
	"context"
	"net/http"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// (#969 R62) the dynamic matcher must anchor prefix matches at path segment
// boundaries: /api/v1/users-v2 must NOT inherit the /api/v1/users admin rows.
// Same canon as #131 (IsAdminEndpoint anchored match) and the
// HasPermissionForRoute boundary comment - this is the third matcher in the
// family and the pin locks the fix in place.
func TestRBACResolver_PrefixSegmentBoundary_R969(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/users", Level: "admin"},
	})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	if !r.Available() {
		t.Fatal("resolver should be available after warm start")
	}
	ctx := context.Background()

	// Family root still matches (handled; grant decision irrelevant here).
	_, handled := r.CheckAccess(ctx, "/api/v1/users", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled {
		t.Error("/api/v1/users must remain handled by the dynamic matcher")
	}
	// Deeper segment inherits the family row.
	_, handled = r.CheckAccess(ctx, "/api/v1/users/123", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled {
		t.Error("/api/v1/users/123 must inherit the /api/v1/users row")
	}
	// Sibling family must NOT inherit: a bare prefix match would have made
	// /api/v1/users-v2 admin-gated (and permission-fallback-blocked) by the
	// /api/v1/users row.
	_, handled = r.CheckAccess(ctx, "/api/v1/users-v2", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if handled {
		t.Error("/api/v1/users-v2 must not inherit /api/v1/users rows (segment boundary)")
	}
	// Trailing-slash variant of the root still matches.
	_, handled = r.CheckAccess(ctx, "/api/v1/users/", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled {
		t.Error("/api/v1/users/ must inherit the /api/v1/users row")
	}
}
