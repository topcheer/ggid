package server

// (#354 R166) regression: the page param previously overwrote the clamped
// offset unconditionally - page=999999999&limit=100 pushed a ~1e12 OFFSET
// into PG (deep scan + per-request COUNT) and MaxInt64 overflowed
// (n-1)*pageSize negative (PG error -> 500 instead of 400). The parsing
// was extracted to applyUsersListPaging so this tests the PRODUCTION code.

import (
	"net/url"
	"testing"
)

func TestApplyUsersListPaging_PageClamp(t *testing.T) {
	cases := []struct {
		name, raw string
		wantOff   int
		wantSize  int
	}{
		{"deep page clamped", "page=999999999&limit=100", 100000, 100},
		{"max int64 no negative overflow", "page=9223372036854775807&limit=100", 100000, 100},
		{"normal page 3", "page=3&limit=50", 100, 50},
		{"garbage page ignored", "page=abc&limit=10", 0, 10},
		{"offset param still clamped", "offset=999999", 0, 0},
		{"explicit offset in range", "offset=5000", 5000, 0},
		{"page overrides offset then clamped", "offset=10&page=2000&limit=100", 100000, 100},
		{"page_size cap", "page_size=5000", 0, 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := url.ParseQuery(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			var pageSize, offset int
			applyUsersListPaging(v, &pageSize, &offset)
			if offset != tc.wantOff {
				t.Fatalf("offset = %d, want %d", offset, tc.wantOff)
			}
			if offset < 0 {
				t.Fatalf("offset must never be negative, got %d", offset)
			}
			if pageSize != tc.wantSize {
				t.Fatalf("pageSize = %d, want %d", pageSize, tc.wantSize)
			}
		})
	}
}
