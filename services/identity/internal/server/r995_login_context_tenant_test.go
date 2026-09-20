package server

// (#995 R71) pins the tenant-scoped shape of the login-context roles batch:
// userRolesBatchQuery must add the r.tenant_id predicate when a tenant is
// supplied, so the auth roles claim (fed by handleUserLoginContext ->
// batchGetUserRoles) can no longer carry the cross-tenant union of a
// user's role rows into a tenant-scoped social token (rbac_dynamic matches
// role names/keys tenant-independently by design, so the claim MUST be
// tenant-limited at the source). Also pins the parity with the
// permissions leg (same handler, same trusted header source).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestUserRolesBatchQuery_TenantScopedSQL_r995(t *testing.T) {
	ids := []uuid.UUID{uuid.New()}
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	sqlStr, args := userRolesBatchQuery(ids, tenant)
	if !strings.Contains(sqlStr, "AND r.tenant_id = $2") {
		t.Fatalf("tenant-scoped SQL must carry the r.tenant_id predicate, got:\n%s", sqlStr)
	}
	if len(args) != 2 || args[1] != tenant {
		t.Fatalf("args = %v, want [userIDs tenant]", args)
	}

	// legacy shape: no tenant context -> unfiltered (display-only callers)
	sqlStr, args = userRolesBatchQuery(ids, uuid.Nil)
	if strings.Contains(sqlStr, "tenant_id") {
		t.Fatalf("Nil tenant must keep the legacy unfiltered shape, got:\n%s", sqlStr)
	}
	if len(args) != 1 {
		t.Fatalf("args = %v, want [userIDs] only", args)
	}
	// both shapes must retain the batch predicate and the LEFT JOIN
	// COALESCE projection that role_name consumers rely on
	for _, frag := range []string{"ur.user_id = ANY($1)", "COALESCE(r.name, r.key"} {
		if !strings.Contains(sqlStr, frag) {
			t.Fatalf("SQL lost %q:\n%s", frag, sqlStr)
		}
	}
}

// Header resolution must be tolerant (Nil fallback) and must parse the
// gateway-trusted value that the permissions leg also consumes.
func TestTenantFromHeader_r995(t *testing.T) {
	tenant := "22222222-2222-2222-2222-222222222222"
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Tenant-ID", tenant)
	if got := tenantFromHeader(req); got.String() != tenant {
		t.Fatalf("tenantFromHeader = %s, want %s", got, tenant)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := tenantFromHeader(req2); got != uuid.Nil {
		t.Fatalf("missing header must resolve to Nil, got %s", got)
	}
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("X-Tenant-ID", "not-a-uuid")
	if got := tenantFromHeader(req3); got != uuid.Nil {
		t.Fatalf("garbage header must resolve to Nil, got %s", got)
	}
}
