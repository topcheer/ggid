package server

// (#1013 R84) identity HTTP server timeout canon pin: identity was the last
// fleet holdout - ReadTimeout 10s covered the whole body (slow legitimate
// SCIM bulk / 10MB CSV uploads cut mid-body on WAN links), headers had no
// deadline (slowloris), and idle keepalives churned at the 10s read budget.
// New() needs a DB pool, so the four-tuple lives in the package-level
// httpServerTimeouts and this pin locks it to the org/policy canon shape
// (#507/#427) without constructing the server.

import (
	"testing"
	"time"
)

func TestHTTPServerTimeouts_FleetCanon_R1013(t *testing.T) {
	cases := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ReadHeaderTimeout (slowloris deadline)", httpServerTimeouts.ReadHeader, 10 * time.Second},
		{"ReadTimeout (whole-body budget, was 10s cutting slow uploads)", httpServerTimeouts.Read, 30 * time.Second},
		{"WriteTimeout (long bulk responses, no SSE face)", httpServerTimeouts.Write, 60 * time.Second},
		{"IdleTimeout (keepalive budget, was defaulting to ReadTimeout)", httpServerTimeouts.Idle, 120 * time.Second},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, tc.got, tc.want)
		}
		if tc.got <= 0 {
			t.Errorf("%s: must be non-zero", tc.name)
		}
	}
}
