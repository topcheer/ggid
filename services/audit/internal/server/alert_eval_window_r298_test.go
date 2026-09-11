package httpserver

import (
	"testing"
	"time"
)

// (#513 R298) alert-evaluate TimeRange must mirror the ITDR twin bound
// (itdr_handler.go: d <= 168h): "876000h" (~100 years) used to pass and
// forced a full-history scan per request. Out-of-range falls back to 1h
// exactly like the twin.
func TestParseEvalWindow_R298(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"1h", time.Hour},
		{"30m", 30 * time.Minute},
		{"168h", 168 * time.Hour}, // boundary kept
		{"876000h", time.Hour},    // ~100y -> fallback
		{"-5m", time.Hour},        // negative -> fallback
		{"garbage", time.Hour},    // parse error -> fallback
		{"", time.Hour},           // empty -> fallback
	}
	for _, c := range cases {
		if got := parseEvalWindow(c.in); got != c.want {
			t.Fatalf("parseEvalWindow(%q) = %v, want %v (#513 R298)", c.in, got, c.want)
		}
	}
}
