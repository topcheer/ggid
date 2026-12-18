package pii

import (
	"net/netip"
	"regexp"
	"strings"
)

// PII obfuscation for log streams and audit trails.
// Masks sensitive data while preserving enough structure for debugging.

var (
	emailRegex      = regexp.MustCompile(`[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`)
	phoneRegex      = regexp.MustCompile(`\+?[0-9]{1,3}?[-.\s]?\(?[0-9]{3}\)?[-.\s]?[0-9]{3,4}[-.\s]?[0-9]{4}`)
	ipRegex         = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	uuidRegex       = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	ssnRegex        = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	creditCardRegex = regexp.MustCompile(`\b(?:\d[ -]*?){13,16}\b`)
)

// MaskEmail masks an email address: "user@example.com" → "u***@e***.com"
func MaskEmail(email string) string {
	parts := strings.SplitN(email, "@", 2)
	if len(parts) != 2 || len(parts[0]) == 0 {
		return "***"
	}
	local := string(parts[0][0]) + "***"
	domainParts := strings.SplitN(parts[1], ".", 2)
	domain := "***"
	if len(domainParts) >= 2 {
		domain = string(domainParts[0][0]) + "***." + domainParts[1]
	}
	return local + "@" + domain
}

// MaskPhone masks a phone number: "+1-234-567-8901" → "+1-***-***-8901"
func MaskPhone(phone string) string {
	if len(phone) <= 4 {
		return strings.Repeat("*", len(phone))
	}
	return strings.Repeat("*", len(phone)-4) + phone[len(phone)-4:]
}

// MaskIP masks an IPv4 address: "192.168.1.100" → "192.168.x.x"
func MaskIP(ip string) string {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return ip
	}
	return parts[0] + "." + parts[1] + ".x.x"
}

// MaskIPForStorage masks an IP address the way an audit record stores it: the
// network the address belongs to, with the host part zeroed, as text that
// PostgreSQL's inet type accepts and prints back unchanged. An IPv4 address
// keeps its first two octets ("192.168.1.100" → "192.168.0.0"), an IPv6
// address its first four groups ("2001:db8:1:2:3:4:5:6" → "2001:db8:1:2::").
// A port and a zone are dropped ("192.168.1.100:443" → "192.168.0.0"). What is
// not an address yields "", so the caller stores none. A masked address goes in
// and comes out unchanged.
//
// MaskIP's "a.b.x.x" is for log lines: it is not an address, and a column of
// type inet rejects it.
func MaskIPForStorage(ip string) string {
	addr, ok := parseAddr(ip)
	if !ok {
		return ""
	}
	bits := 64
	if addr.Is4() {
		bits = 16
	}
	return netip.PrefixFrom(addr, bits).Masked().Addr().String()
}

// parseAddr reads an address out of what a service records for a client: the
// address alone, with a port ("192.0.2.1:443", "[2001:db8::1]:443"), or with
// a zone ("fe80::1%eth0").
func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		s = ap.Addr().String()
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	// An IPv4 address that reached us written as IPv6 ("::ffff:192.0.2.1") is
	// masked as the IPv4 address it is.
	return addr.Unmap(), true
}

// MaskUUID keeps only the first segment: "550e8400-e29b-..." → "550e8400-****-..."
func MaskUUID(id string) string {
	parts := strings.SplitN(id, "-", 2)
	if len(parts) < 2 {
		return id
	}
	return parts[0] + "-****-****-****-************"
}

// Obfuscate applies all masking rules to a string (for log output).
func Obfuscate(s string) string {
	s = emailRegex.ReplaceAllStringFunc(s, MaskEmail)
	s = phoneRegex.ReplaceAllStringFunc(s, MaskPhone)
	s = ipRegex.ReplaceAllStringFunc(s, MaskIP)
	s = uuidRegex.ReplaceAllStringFunc(s, MaskUUID)
	s = ssnRegex.ReplaceAllStringFunc(s, func(string) string { return "***-**-****" })
	s = creditCardRegex.ReplaceAllStringFunc(s, func(string) string { return "****-****-****-****" })
	return s
}
