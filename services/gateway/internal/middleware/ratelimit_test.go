package middleware

import (
	"net/http"
	"testing"
)

// (#675 R60) private-range peers are NOT trusted proxies: spoofed XFF must
// not become a rate-limit key source (aligns with router strict semantics).
func TestIsTrustedProxy_NoPrivateBlanketTrust(t *testing.T) {
	for _, host := range []string{"10.1.2.3", "192.168.5.5", "172.20.1.9", "169.254.1.1"} {
		if isTrustedProxy(host) {
			t.Fatalf("private-range host %s must not be blanket-trusted", host)
		}
	}
	if !isTrustedProxy("127.0.0.1") {
		t.Fatal("loopback default must remain trusted")
	}
}

// (pentest 2026-12 S2-4) the ggid.dev ingress is Traefik on a 10.42.x.x pod
// whose IP rotates on every restart, so trust must be expressible as a CIDR.
// With the exact-IP-only map the ingress could not be configured as trusted
// and every public client keyed on the ingress pod's RemoteAddr: ONE shared
// bucket per route for the whole internet (trivial login/register lockout)
// and no real per-IP enforcement.
func TestTrustedProxyCIDR_KeysOnRightmostXFF(t *testing.T) {
	saved := trustedProxyNets
	t.Cleanup(func() { trustedProxyNets = saved })
	trustedProxyNets = parseTrustedProxyNets("10.42.0.0/16, 192.0.2.7 , bogus/99")
	if len(trustedProxyNets) != 2 {
		t.Fatalf("want 2 valid nets (CIDR + bare IP promoted to /32, invalid skipped), got %d", len(trustedProxyNets))
	}
	if !isTrustedProxy("10.42.0.9") || !isTrustedProxy("192.0.2.7") {
		t.Fatal("CIDR member and bare-IP entry must be trusted")
	}
	if isTrustedProxy("10.43.0.9") || isTrustedProxy("192.0.2.8") {
		t.Fatal("trust must not widen beyond the configured CIDR /32")
	}

	// Trusted ingress peer (no X-Real-IP, Traefik style): key = the client
	// IP the ingress appended to X-Forwarded-For.
	r := &http.Request{RemoteAddr: "10.42.0.9:443", Header: http.Header{}}
	r.Header.Set("X-Forwarded-For", "203.0.113.50")
	if got := clientIPFromRequest(r); got != "203.0.113.50" {
		t.Fatalf("trusted ingress: want rightmost XFF client, got %q", got)
	}
	// A different client behind the SAME ingress pod gets a DIFFERENT bucket.
	r2 := &http.Request{RemoteAddr: "10.42.0.9:443", Header: http.Header{}}
	r2.Header.Set("X-Forwarded-For", "198.51.100.77")
	if got := clientIPFromRequest(r2); got != "198.51.100.77" {
		t.Fatalf("second client: want its own XFF IP, got %q", got)
	}
	// Untrusted peer with a forged XFF: the honest peer IP wins (#123 R51).
	r3 := &http.Request{RemoteAddr: "203.0.113.9:443", Header: http.Header{}}
	r3.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := clientIPFromRequest(r3); got != "203.0.113.9" {
		t.Fatalf("untrusted peer: forged XFF must be ignored, got %q", got)
	}
}
