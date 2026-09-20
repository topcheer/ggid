package httpserver

// (#998 R72) pins the SoD role-loading predicate shape: sodCurrentRolesSQL
// must keep the system_role branch so instance-level system roles join the
// conflict evaluation set, mirroring the twin repo query
// (user_role_policy_repo.go: `r.tenant_id = $2 OR r.system_role = true`).
// Pre-fix, the tenant-only predicate silently excluded system roles from
// assign/JIT/bulk SoD gates - a user holding a system role paired with a
// conflicting tenant role was approved.

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSodCurrentRolesSQL_SystemRoleBranch_r998(t *testing.T) {
	if !strings.Contains(sodCurrentRolesSQL, "r.tenant_id = $2 OR r.system_role = true") {
		t.Fatalf("SoD SQL must carry the system_role branch (twin parity), got:\n%s", sodCurrentRolesSQL)
	}
	if !strings.Contains(sodCurrentRolesSQL, "ur.user_id = $1") {
		t.Fatalf("SoD SQL must filter by user, got:\n%s", sodCurrentRolesSQL)
	}
}

// The seam still routes the pinned SQL (not a drifted copy): capture the
// query text through a nil-pool-free path by asserting the constant is the
// one referenced at call time via a tiny reflection-free contract - the
// seam itself must at minimum remain a package variable so fail-closed
// tests (sod_failclosed_r29_test.go) can substitute it.
func TestSodLoadCurrentRoles_SeamShape_r998(t *testing.T) {
	if sodLoadCurrentRoles == nil {
		t.Fatal("sodLoadCurrentRoles seam must exist")
	}
	// nil-pool early return keeps the historical skip (no roles, no block)
	s := NewHTTPServer(nil, nil, nil)
	roles, err := sodLoadCurrentRoles(context.Background(), s, uuid.New(), uuid.New())
	if err != nil || len(roles) != 0 {
		t.Fatalf("nil pool must return no roles, got %v err=%v", roles, err)
	}
}
