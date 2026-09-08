package middleware

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
)

// IPAllowlist checks if a client IP is in the allowed list.
type IPAllowlist struct {
	// CIDRs per tenant. Empty list = allow all (default open).
	tenantCIDRs map[string][]*net.IPNet
}

// NewIPAllowlist creates a new IP allowlist with the given tenant CIDRs.
func NewIPAllowlist(tenantCIDRs map[string][]*net.IPNet) *IPAllowlist {
	return &IPAllowlist{tenantCIDRs: tenantCIDRs}
}

// Middleware enforces IP restrictions. If a tenant has CIDRs configured,
// only requests from those IPs are allowed. No CIDRs = open access.
func (al *IPAllowlist) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, _ := r.Context().Value(TenantIDKey).(string)
		if tenantID == "" {
			next.ServeHTTP(w, r)
			return
		}

		cidrs, ok := al.tenantCIDRs[tenantID]
		if !ok || len(cidrs) == 0 {
			next.ServeHTTP(w, r)
			return
		}

		clientIP := extractClientIP(r)
		ip := net.ParseIP(clientIP)
		if ip == nil {
			allowListDeny(w, "invalid client IP")
			return
		}

		for _, cidr := range cidrs {
			if cidr.Contains(ip) {
				next.ServeHTTP(w, r)
				return
			}
		}

		allowListDeny(w, "IP not allowed")
	})
}

// extractClientIP gets the real client IP from headers or RemoteAddr.
// Aligned with clientIPFromRequest (R12 P1): only the rightmost XFF
// entry (added by our trusted ingress) is trusted; X-Real-IP and the
// leftmost XFF entries are client-spoofable and must not unlock the
// IP allowlist.
func extractClientIP(r *http.Request) string {
	return clientIPFromRequest(r)
}

// ParseCIDRs converts a list of CIDR strings to net.IPNet.
func ParseCIDRs(cidrs ...string) []*net.IPNet {
	var result []*net.IPNet
	for _, cidr := range cidrs {
		// Single IP without mask → /32 for IPv4
		if !strings.Contains(cidr, "/") {
			ip := net.ParseIP(cidr)
			if ip != nil {
				if ip.To4() != nil {
					cidr += "/32"
				} else {
					cidr += "/128"
				}
			}
		}
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		result = append(result, ipNet)
	}
	return result
}

func allowListDeny(w http.ResponseWriter, msg string) {
	// (#443 R232 sa-89 follow-up) canonical nested envelope.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": "permission_denied", "message": msg},
	})
}
