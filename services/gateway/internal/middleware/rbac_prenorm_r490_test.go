package middleware

// (R490 N1) CheckAccess must do zero string allocations when matching the
// user's roles against snapshot permission rows: the row-side role keys are
// pre-normalized (lowercase) at snapshot build (storeSnapshot), so the
// per-request loop is pure map lookups. This pin covers behavior (mixed-case
// role names still match) and would catch a regression back to per-row
// strings.ToLower (which cannot be asserted directly, but the mixed-case
// match is the observable contract of the normalization).

import (
	"context"
	"testing"
)

func TestCheckAccess_SnapshotPreNormalizedRoles_R490(t *testing.T) {
	r := &RBACResolver{}
	// Mixed-case role name and key - exactly what ToLower normalization
	// exists for (role display names carry capitals, jwt_claims.go).
	rows := []routePermRow{
		{RoleName: "ERP Manager", RoleKey: "ErpManager", Prefix: "/api/v1/erp/", Level: "write"},
	}
	r.storeSnapshot(rows)
	r.everLoaded = true

	claims := JWTCClaims{Subject: "u1", Roles: []string{"erp manager"}}
	allow, handled := r.CheckAccess(context.Background(), "/api/v1/erp/orders", "GET", claims)
	if !handled || !allow {
		t.Errorf("lowercased role name match: allow=%v handled=%v, want true/true", allow, handled)
	}

	// Role-key match through the second pre-normalized field.
	claims = JWTCClaims{Subject: "u1", Roles: []string{"erpmanager"}}
	allow, handled = r.CheckAccess(context.Background(), "/api/v1/erp/orders", "GET", claims)
	if !handled || !allow {
		t.Errorf("lowercased role key match: allow=%v handled=%v, want true/true", allow, handled)
	}

	// Unrelated role still denied on a matching prefix.
	claims = JWTCClaims{Subject: "u1", Roles: []string{"viewer"}}
	allow, handled = r.CheckAccess(context.Background(), "/api/v1/erp/orders", "GET", claims)
	if !handled || allow {
		t.Errorf("unrelated role: allow=%v handled=%v, want false/true", allow, handled)
	}

	// (sa-77) allocation pin: all-lowercase roles take ToLower's zero-alloc
	// ASCII fast path, so the only allocations left are the per-request
	// userRoles map build (~1-2). A regression back to per-row
	// strings.ToLower in the loop would blow past this bound.
	allocs := testing.AllocsPerRun(200, func() {
		r.CheckAccess(context.Background(), "/api/v1/erp/orders", "GET",
			JWTCClaims{Subject: "u1", Roles: []string{"erp manager"}})
	})
	if allocs > 4 {
		t.Errorf("CheckAccess allocs = %.0f per call, want <= 4 (map build only)", allocs)
	}
}
