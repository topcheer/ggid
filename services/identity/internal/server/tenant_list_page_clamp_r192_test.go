package server

import (
	"strings"
	"testing"
)

// (#R191 sa-142, fixed af7cd0ce1) a platform-admin page=MaxInt64 made
// (page-1)*pageSize wrap int64 negative -> PG 'OFFSET must not be negative'
// -> 500. The clamp must keep the OFFSET argument non-negative at extremes.
func TestBuildTenantListQuery_PageClamp(t *testing.T) {
	cases := []struct {
		name     string
		pageStr  string
		pageSize string
	}{
		{"max int64", "9223372036854775807", "100"},
		{"far beyond clamp", "999999999999", "500"},
		{"just beyond clamp", "1000001", "100"},
	}
	for _, c := range cases {
		q, args := buildTenantListQuery(true, "", c.pageStr, c.pageSize)
		if !strings.Contains(q, "OFFSET") {
			t.Fatalf("%s: platform-admin query must paginate", c.name)
		}
		off, ok := args[1].(int)
		if !ok || off < 0 {
			t.Fatalf("%s: OFFSET arg must be non-negative int, got %#v", c.name, args[1])
		}
		if off > 500_000_000 { // (1e6-1)*500 = 499,999,500 max under both clamps
			t.Fatalf("%s: OFFSET arg must be clamped to <=1e6*500, got %d", c.name, off)
		}
	}
	// Normal pagination unchanged.
	_, args := buildTenantListQuery(true, "", "3", "50")
	if off, ok := args[1].(int); !ok || off != 100 {
		t.Fatalf("page=3,size=50 must keep OFFSET=100, got %#v", args[1])
	}
}
