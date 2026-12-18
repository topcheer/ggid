package router

import (
	"net/http"
	"testing"
)

// (#394 R202) the Director strip block must be strip-then-rederive:
// client-supplied X-Real-IP is never trusted, but the gateway re-injects a
// vouched value so downstream auth (password-reset cooldown key, login/MFA/
// audit attribution) is per-client instead of per-gateway-pod.
func TestRederiveClientIP(t *testing.T) {
	trusted := parseTrustedProxies([]string{"10.0.0.0/8"})

	// (a) untrusted peer + spoofed header: honesty wins, spoof stripped.
	req := &http.Request{RemoteAddr: "203.0.113.9:44321", Header: http.Header{}}
	req.Header.Set("X-Real-IP", "1.2.3.4")
	if got := rederiveClientIP(req, trusted); got != "203.0.113.9" {
		t.Fatalf("untrusted peer: must re-inject honest peer IP, got %q", got)
	}

	// (b) trusted proxy peer (nginx): the X-Real-IP IT set is the client.
	req = &http.Request{RemoteAddr: "10.1.2.3:9999", Header: http.Header{}}
	req.Header.Set("X-Real-IP", "198.51.100.7")
	if got := rederiveClientIP(req, trusted); got != "198.51.100.7" {
		t.Fatalf("trusted peer: must keep nginx-set client IP, got %q", got)
	}

	// (c) trusted peer but GARBAGE header (probe-resistant): fall to peer.
	req = &http.Request{RemoteAddr: "10.1.2.3:9999", Header: http.Header{}}
	req.Header.Set("X-Real-IP", "not-an-ip")
	if got := rederiveClientIP(req, trusted); got != "10.1.2.3" {
		t.Fatalf("trusted peer + garbage header: must fall to peer IP, got %q", got)
	}

	// (d) no trust list at all: always the honest peer.
	req = &http.Request{RemoteAddr: "203.0.113.9:44321", Header: http.Header{}}
	req.Header.Set("X-Real-IP", "1.2.3.4")
	if got := rederiveClientIP(req, nil); got != "203.0.113.9" {
		t.Fatalf("nil trust list: must be peer IP, got %q", got)
	}
}

func TestParseTrustedProxies(t *testing.T) {
	// bare IP promoted to /32; invalid entry skipped, never widening trust.
	got := parseTrustedProxies([]string{"10.0.0.5", "192.168.0.0/16", "bogus"})
	if len(got) != 2 {
		t.Fatalf("want 2 valid nets, got %d", len(got))
	}
	if got[0].String() != "10.0.0.5/32" {
		t.Fatalf("bare IP must become /32, got %s", got[0].String())
	}
	if len(parseTrustedProxies([]string{"bogus"})) != 0 {
		t.Fatal("invalid-only list must yield empty, never a wildcard")
	}
}

// (pentest 2026-12 S2-4) Traefik-style ingress (ggid.dev k3s) never sets
// X-Real-IP - it only appends X-Forwarded-For. Without the XFF branch every
// public client was re-injected as the ingress pod IP (shared limiter bucket
// per route, pod-IP attribution in auth sessions/audit).
func TestRederiveClientIP_XFFRightmostForTrustedPeer(t *testing.T) {
	trusted := parseTrustedProxies([]string{"10.42.0.0/16"})

	// (e) trusted peer, no X-Real-IP, XFF chain: rightmost = the entry the
	// trusted peer itself appended.
	req := &http.Request{RemoteAddr: "10.42.0.9:443", Header: http.Header{}}
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.50")
	if got := rederiveClientIP(req, trusted); got != "203.0.113.50" {
		t.Fatalf("trusted peer: want rightmost XFF entry, got %q", got)
	}
	// (f) X-Real-IP still wins when the trusted peer set one (nginx style).
	req = &http.Request{RemoteAddr: "10.42.0.9:443", Header: http.Header{}}
	req.Header.Set("X-Real-IP", "198.51.100.7")
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.50")
	if got := rederiveClientIP(req, trusted); got != "198.51.100.7" {
		t.Fatalf("X-Real-IP precedence: got %q", got)
	}
	// (g) UNTRUSTED peer with forged XFF: honest peer, never the forged value.
	req = &http.Request{RemoteAddr: "203.0.113.9:443", Header: http.Header{}}
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := rederiveClientIP(req, trusted); got != "203.0.113.9" {
		t.Fatalf("untrusted peer + forged XFF: must be peer, got %q", got)
	}
	// (h) trailing empty / garbage entries are skipped, not returned.
	req = &http.Request{RemoteAddr: "10.42.0.9:443", Header: http.Header{}}
	req.Header.Set("X-Forwarded-For", "203.0.113.50, , not-an-ip")
	if got := rederiveClientIP(req, trusted); got != "203.0.113.50" {
		t.Fatalf("garbage tail: want last VALID entry, got %q", got)
	}
}
