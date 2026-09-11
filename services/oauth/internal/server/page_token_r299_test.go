package server

import "testing"

// (#514 R299) the old guard `v == 1 && err != nil` was dead code: a
// single-verb %d Sscanf never returns v==1 with a non-nil err, so the
// "fall back to 0" comment lied. parsePageToken makes the real contract
// explicit: fully-parsed leading numbers are kept (incl. partial-input
// like "123abc" -> 123), anything else resets to 0.
func TestParsePageToken_R299(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"0", 0},
		{"42", 42},
		{"garbage", 0},  // v==0 -> reset
		{"123abc", 123}, // single-verb Sscanf: v==1, nil err -> leading number kept (dead old guard never ran)
		{"-5", -5},      // numeric negatives pass through (bounds are the caller's job)
		{"12 34", 12},   // Sscanf stops after the verb at the space
	}
	for _, c := range cases {
		if got := parsePageToken(c.in); got != c.want {
			t.Fatalf("parsePageToken(%q) = %d, want %d (#514 R299)", c.in, got, c.want)
		}
	}
}
