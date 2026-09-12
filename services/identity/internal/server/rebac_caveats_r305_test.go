package server

import (
	"testing"
	"time"
)

// (#525 R305) ip_range and expires_at caveats must fail CLOSED with real
// CIDR semantics: the old TrimSuffix("0") prefix hack over/under-matched
// and both unevaluable and malformed values allowed.
func TestCaveatIPRange_ParseCIDR_R305(t *testing.T) {
	for _, tc := range []struct {
		name string
		cidr string
		ip   string
		want bool
	}{{
		name: "inside /24", cidr: "10.1.1.20/24", ip: "10.1.1.200", want: true, // old hack missed
	}, {
		name: "inside /24 sibling", cidr: "10.1.1.20/24", ip: "10.1.1.3", want: true, // old hack missed
	}, {
		name: "outside /24", cidr: "10.1.1.20/24", ip: "10.1.2.1", want: false,
	}, {
		name: "/8 contains subnets", cidr: "10.0.0.0/8", ip: "10.5.7.9", want: true, // old hack missed
	}, {
		name: "outside /8", cidr: "10.0.0.0/8", ip: "192.168.0.1", want: false,
	}, {
		name: "malformed CIDR denies", cidr: "10.1.1", ip: "10.1.1.1", want: false, // was allow
	}, {
		name: "missing ip denies", cidr: "10.0.0.0/8", ip: "", want: false, // was allow
	}, {
		name: "missing cidr denies", cidr: "", ip: "10.0.0.1", want: false, // was allow
	}} {
		if got := evaluateCaveatCondition("ip_range", tc.cidr, map[string]any{"ip": tc.ip}); got != tc.want {
			t.Fatalf("%s: got %v want %v (#525 R305)", tc.name, got, tc.want)
		}
	}
}

func TestCaveatExpiresAt_FailClosed_R305(t *testing.T) {
	future := time.Now().Add(time.Hour).Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		exp  string
		want bool
	}{{
		name: "valid future allows", exp: future, want: true,
	}, {
		name: "valid past denies", exp: past, want: false,
	}, {
		name: "malformed denies (was allow = never expires)", exp: "not-a-time", want: false,
	}, {
		name: "empty denies", exp: "", want: false,
	}} {
		if got := evaluateCaveatCondition("expires_at", tc.exp, map[string]any{}); got != tc.want {
			t.Fatalf("%s: got %v want %v (#525 R305)", tc.name, got, tc.want)
		}
	}
}
