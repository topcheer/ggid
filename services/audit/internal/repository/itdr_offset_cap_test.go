package repository

// (#583 R28 sa-54) ITDR ?page=9223372036854775807 overflowed (page-1)*20
// negative -> PG "OFFSET must not be negative" -> 500. The clamp keeps
// every hostile page degenerate-bounded instead.

import "testing"

func TestClampOffset583(t *testing.T) {
	cases := []struct {
		name string
		in   int
		want int
	}{
		{"normal passes", 40, 40},
		{"zero passes", 0, 0},
		{"negative wraps to cap", -1, 100000},
		{"huge positive to cap", 9223372036854775807, 100000},
		{"overflow product negative", func() int { p := 9223372036854775807 / 2; return p * 20 }(), 100000},
		{"boundary cap", 100000, 100000},
		{"boundary cap+1", 100001, 100000},
	}
	for _, tc := range cases {
		if got := clampOffset583(tc.in); got != tc.want {
			t.Errorf("%s: clampOffset583(%d)=%d want %d", tc.name, tc.in, got, tc.want)
		}
	}
}
