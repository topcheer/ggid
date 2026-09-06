package server

import (
	"strings"
	"testing"
)

// (#200 R78) the platform-admin tenant listing used to SELECT the entire
// tenants table with no LIMIT while CIAM self-registration grows it
// organically. The query builder must now always paginate the admin branch
// (cap 500) and keep non-admins pinned to their own tenant.
func TestBuildTenantListQuery_Pagination(t *testing.T) {
	// Platform admin: LIMIT/OFFSET appended with sane defaults.
	q, args := buildTenantListQuery(true, "", "", "")
	if !strings.Contains(q, "LIMIT") || !strings.Contains(q, "OFFSET") {
		t.Fatalf("admin query must be paginated, got: %s", q)
	}
	if len(args) != 2 || args[0] != 100 || args[1] != 0 {
		t.Errorf("default page 1/size 100 expected, got args=%v", args)
	}

	// Cap at 500 regardless of the requested size.
	_, args = buildTenantListQuery(true, "", "3", "5000")
	if args[0] != 500 || args[1] != 1000 {
		t.Errorf("cap 500 + offset (3-1)*500 expected, got args=%v", args)
	}

	// Malformed params fall back to defaults (no panic, no zero/negative).
	_, args = buildTenantListQuery(true, "", "abc", "-7")
	if args[0] != 100 || args[1] != 0 {
		t.Errorf("malformed params must default, got args=%v", args)
	}

	// Non-admin: pinned to own tenant, NO pagination terms (single row).
	q, args = buildTenantListQuery(false, "tid-1", "", "")
	if !strings.Contains(q, "WHERE id::text = $1") || strings.Contains(q, "LIMIT") {
		t.Errorf("non-admin must be filtered without LIMIT, got: %s", q)
	}
	if len(args) != 1 {
		t.Errorf("non-admin single arg expected, got %v", args)
	}

	// Non-admin without tenant header: fail closed (empty query).
	if q, _ := buildTenantListQuery(false, "", "", ""); q != "" {
		t.Errorf("missing tenant header must yield empty query, got: %s", q)
	}
}

// (#362 R171) the listing must carry the FULL corpus total through the
// page window (COUNT(*) OVER()) - the old response emitted total=len(page
// rows), hiding every tenant past page 1 from paginators and the console
// admin page.
func TestBuildTenantListQuery_CarriesCorpusTotal(t *testing.T) {
	for _, admin := range []bool{true, false} {
		q, _ := buildTenantListQuery(admin, "tid-1", "", "")
		if !strings.Contains(q, "COUNT(*) OVER()") {
			t.Fatalf("admin=%v query must include COUNT(*) OVER() for a true total, got: %s", admin, q)
		}
	}
}
