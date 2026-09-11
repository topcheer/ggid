package server

import (
	"testing"

	"github.com/google/uuid"
)

// (#513 R298) gRPC list pagination must mirror the HTTP twin bounds
// (user_search_handler.go: n<=100, offset<=100000): a negative pageToken
// used to reach SQL as a negative OFFSET ("OFFSET must not be negative"
// -> 500) and huge offsets forced skip-scans. The repo clamps LIMIT
// anyway (pg_repo.go), this closes the handler-side asymmetry.
func TestClampListBounds_R298(t *testing.T) {
	cases := []struct {
		ps, off, wantPS, wantOff int
	}{
		{0, 0, 50, 0},          // default
		{-5, 0, 50, 0},         // negative page size -> default
		{100, 0, 100, 0},       // boundary kept
		{101, 0, 50, 0},        // over cap -> default
		{1000000000, 0, 50, 0}, // the reported payload
		{20, -1, 20, 0},        // negative offset -> 0
		{20, 100000, 20, 100000},
		{20, 100001, 20, 0}, // over cap -> 0
	}
	for _, c := range cases {
		ps, off := clampListBounds(c.ps, c.off)
		if ps != c.wantPS || off != c.wantOff {
			t.Fatalf("clampListBounds(%d,%d) = (%d,%d), want (%d,%d) (#513 R298)", c.ps, c.off, ps, off, c.wantPS, c.wantOff)
		}
	}
	_ = uuid.Nil
}
