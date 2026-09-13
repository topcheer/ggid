package httpserver

// (#590 R30) usage fallback GET used to copy up to 100000 records (maxSize)
// wholesale under RLock per request - tens of MB blocking ingest Add() in
// exactly the degraded mode it serves. snapshotFiltered copies only the
// tenant+cutoff matches under the same lock. Pin: filter correctness both
// dimensions, empty result, and that stale/foreign records never surface.

import (
	"testing"
	"time"
)

func TestUsageSnapshot_FilteredCopy(t *testing.T) {
	st := newUsageStore()
	now := time.Now().UTC()
	st.Add([]UsageRecord{{TenantID: "t1", Path: "/a", Timestamp: now}})
	st.Add([]UsageRecord{{TenantID: "t2", Path: "/b", Timestamp: now}})
	st.Add([]UsageRecord{{TenantID: "t1", Path: "/old", Timestamp: now.Add(-48 * time.Hour)}})

	got := st.snapshotFiltered("t1", now.Add(-24*time.Hour))
	if len(got) != 1 || got[0].Path != "/a" {
		t.Fatalf("expected only fresh t1 record, got %+v", got)
	}
	if all := st.snapshotFiltered("", now.Add(-72*time.Hour)); len(all) != 3 {
		t.Fatalf("empty filter must keep all records, got %d", len(all))
	}
	if none := st.snapshotFiltered("t1", now.Add(1*time.Hour)); len(none) != 0 {
		t.Fatalf("future cutoff must yield empty, got %d", len(none))
	}
}
