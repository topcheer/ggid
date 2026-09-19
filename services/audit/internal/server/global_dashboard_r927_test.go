package httpserver

import "testing"

// (#927 R48) global audit dashboard offset must be capped like limit:
// an unbounded OFFSET is a full-scan amplifier on the platform-admin
// cross-tenant path (audit_events ~8.6M rows/day pre-retention).
func TestClampDashboardOffset_R927(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 0},                    // absent
		{"0", 0},                   // zero is valid
		{"25", 25},                 // normal
		{"100000", 100000},         // exactly at cap
		{"100001", 0},              // one over cap -> default 0
		{"9223372036854775807", 0}, // MaxInt64 -> default 0 (was: passed through)
		{"-5", 0},                  // negative -> default 0
		{"garbage", 0},             // unparseable -> default 0
		{"50abc", 50},              // Sscanf prefix parse keeps prefix behavior
	}
	for _, tc := range cases {
		if got := clampDashboardOffset(tc.raw); got != tc.want {
			t.Errorf("clampDashboardOffset(%q) = %d, want %d (#927)", tc.raw, got, tc.want)
		}
	}
}
