package middleware

// (#80 R36) Regression: system-role route rows must apply globally. The
// previous per-tenant equality check silently dropped every row for tenants
// whose id differed from the seeding tenant (post-042 tenants provisioned
// via seedDefaultRoles get no role_route_permissions rows of their own),
// leaving the dynamic RBAC subsystem inert for them.

import (
	"context"
	"net/http"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestRBACResolver_SystemRoleRowsAreGlobal(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	// Row seeded under a DIFFERENT tenant than the caller (the 042 shape:
	// rows attach to whichever tenant's system roles existed at migration).
	otherTenant := uuid.New().String()
	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/users", Level: "admin", TenantID: otherTenant},
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/api/v1/users", Level: "read", TenantID: otherTenant},
	})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	if !r.Available() {
		t.Fatal("resolver should be available after warm start")
	}
	ctx := context.Background()

	// Caller from an unrelated tenant (post-042 provisioning shape): the
	// JWT roles claim carries role NAMES, which match the (name,key) rows.
	claims := JWTCClaims{
		TenantID: uuid.New().String(),
		Roles:    []string{"Administrator"},
	}
	allow, handled := r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, claims)
	if !handled || !allow {
		t.Errorf("admin role from different tenant: allow=%v handled=%v - system-role rows must apply globally (#80)", allow, handled)
	}

	viewer := JWTCClaims{TenantID: uuid.New().String(), Roles: []string{"Viewer"}}
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodGet, viewer)
	if !handled || !allow {
		t.Errorf("viewer GET from different tenant: allow=%v handled=%v", allow, handled)
	}
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, viewer)
	if !handled || allow {
		t.Errorf("viewer POST must stay denied: allow=%v handled=%v", allow, handled)
	}

	// No-role caller stays denied (fail-closed unchanged).
	none := JWTCClaims{TenantID: uuid.New().String()}
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, none)
	if !handled || allow {
		t.Errorf("no-role caller must stay denied: allow=%v handled=%v", allow, handled)
	}
}

// (#796 R36) the joiner-flow family (bare /api/v1/flows alias + the two
// identity-port routes) must sit in the admin set - third bare-alias escape
// after SoD (#181) and SOAR (#761); journeys sibling (#295) was already in.
func TestIsAdminEndpoint_JoinerFlowAliases_R36(t *testing.T) {
	for _, p := range []string{
		"/api/v1/flows",
		"/api/v1/flows/flow-123",
		"/api/v1/identity/flows",
		"/api/v1/identity/flows/abc",
		"/api/v1/identity/joiner-flow",
		"/api/v1/identity/joiner-flow/x",
	} {
		if !IsAdminEndpoint(p) {
			t.Errorf("IsAdminEndpoint(%q) = false, want true (#796 R36 joiner-flow alias escape)", p)
		}
	}
	// Anchor check: unrelated flows-suffixed paths must NOT be swept in.
	for _, p := range []string{
		"/api/v1/flowsX", "/api/v1/workflows", "/api/v1/identity/flowsheet",
	} {
		if IsAdminEndpoint(p) {
			t.Errorf("IsAdminEndpoint(%q) = true, want false (anchored match regression)", p)
		}
	}
}
