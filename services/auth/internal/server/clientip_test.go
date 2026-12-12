package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#498 R286) regression: proxy headers are honored ONLY from a trusted
// (private-network) TCP peer, XFF resolves RIGHTMOST, and X-Real-IP is
// ignored when the peer is untrusted. Previously the leftmost XFF entry
// and a raw X-Real-IP minted attacker-chosen rate-limit/audit keys.

func TestClientIPTrustedPeerRightmost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "10.0.0.5:12345" // gateway / private overlay
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if got := clientIP(r); got != "198.51.100.7" {
		t.Fatalf("trusted peer should resolve rightmost XFF entry, got %q", got)
	}
}

func TestClientIPUntrustedPeerIgnoresHeaders(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "203.0.113.99:4444" // external client
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	r.Header.Set("X-Real-IP", "5.6.7.8")
	if got := clientIP(r); got != "203.0.113.99" {
		t.Fatalf("untrusted peer must fall back to RemoteAddr host, got %q", got)
	}
}

func TestClientIPRealIPAfterXFFTrusted(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "192.168.1.2:80"
	r.Header.Set("X-Real-IP", "198.51.100.7")
	if got := clientIP(r); got != "198.51.100.7" {
		t.Fatalf("trusted peer without XFF should honor X-Real-IP, got %q", got)
	}
}

func TestClientIPFromRequestRightmost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "10.1.2.3:9999"
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if got := clientIPFromRequest(r); got != "198.51.100.7" {
		t.Fatalf("audit attribution should use rightmost entry, got %q", got)
	}
}

func TestClientIPFromRequestUntrusted(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "203.0.113.99:4444"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := clientIPFromRequest(r); got != "203.0.113.99" {
		t.Fatalf("untrusted peer must ignore XFF, got %q", got)
	}
}

// The shape of a request that came through the gateway, as production saw it:
// the gateway sets X-Real-IP to the address it vouched for, and Go's
// ReverseProxy then adds X-Forwarded-For with the gateway's own TCP peer, the
// ingress pod. Reading the forwarded chain first attributed every request to
// that pod: one brute-force bucket for every client, sessions and audit events
// naming a cluster address.
func TestClientIPGatewayVouchedValueFirst(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "10.42.1.23:54321" // the gateway pod
	r.Header.Set("X-Real-IP", "203.0.113.9")
	r.Header.Set("X-Forwarded-For", "10.42.0.7") // the ingress pod, added after the gateway's director
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("the address the gateway vouched for should come first, got %q", got)
	}
	// Audit attribution is the same address.
	if got := clientIPFromRequest(r); got != "203.0.113.9" {
		t.Fatalf("audit attribution should name the same address, got %q", got)
	}
}

// A vouched value that is not an address is not used: the forwarded chain and
// then the peer decide.
func TestClientIPVouchedValueMustBeAnAddress(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "10.42.1.23:54321"
	r.Header.Set("X-Real-IP", "not-an-ip")
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if got := clientIP(r); got != "198.51.100.7" {
		t.Fatalf("a vouched value that is not an address should be skipped, got %q", got)
	}
	r.Header.Del("X-Forwarded-For")
	if got := clientIP(r); got != "10.42.1.23" {
		t.Fatalf("with nothing usable in the headers the peer decides, got %q", got)
	}
}
