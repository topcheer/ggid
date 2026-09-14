package middleware

import "testing"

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
