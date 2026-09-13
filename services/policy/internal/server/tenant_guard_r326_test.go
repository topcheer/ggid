package httpserver

import "testing"

// (#571 F3 R326) rowMatchesTenant pins the strict tenant guard that now
// fronts policy_map reads (tags GET/List/Store, inheritance GET, snapshot
// List/rollback) - foreign and unattributed rows are invisible, mirroring
// the approval_handler convention.
func TestRowMatchesTenant_R326(t *testing.T) {
	ct := "11111111-1111-1111-1111-111111111111"
	if rowMatchesTenant(map[string]any{"tenant_id": ct}, ct) != true {
		t.Fatal("own-tenant row rejected (#571 F3 R326)")
	}
	if rowMatchesTenant(map[string]any{"tenant_id": "22222222-2222-2222-2222-222222222222"}, ct) != false {
		t.Fatal("foreign-tenant row served (#571 F3 R326)")
	}
	if rowMatchesTenant(map[string]any{}, ct) != false {
		t.Fatal("unattributed row served (#571 F3 R326 - legacy rows invisible to tenant-bound queries)")
	}
	if rowMatchesTenant(nil, ct) != false {
		t.Fatal("nil row served (#571 F3 R326)")
	}
}
