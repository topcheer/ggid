package middleware

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// warnEmptyHostAllowlistOnce keeps the disabled-validation warning to one
// line per process regardless of how many times the middleware is built.
var warnEmptyHostAllowlistOnce sync.Once

// HostValidationConfig configures the Host header allowlist.
type HostValidationConfig struct {
	// AllowedHosts is the list of permitted Host header values.
	// May include port suffixes (e.g. "example.com:8080").
	AllowedHosts []string
	// AllowPortStripping allows the middleware to strip the port before matching.
	AllowPortStripping bool
	// AllowedPorts is the list of ports allowed in Host header. Empty = any.
	AllowedPorts []string
}

// HostValidation returns middleware that validates the Host header against an allowlist.
// This prevents DNS rebinding attacks where an attacker uses their domain to reach
// internal services that trust localhost.
func HostValidation(cfg HostValidationConfig) func(http.Handler) http.Handler {
	hostSet := make(map[string]bool)
	for _, h := range cfg.AllowedHosts {
		hostSet[strings.ToLower(strings.TrimSpace(h))] = true
	}
	// (R47) empty allowlist keeps the historical allow-all semantics (a
	// multi-tenant SaaS legitimately serves wildcard customer domains), but
	// it silently disables DNS-rebinding protection - make that loud instead
	// of silent (mirrors warnEmptyInternalAuthSecret's one-line precedent).
	if len(hostSet) == 0 {
		warnEmptyHostAllowlistOnce.Do(func() {
			slog.Warn("HostValidation: empty allowlist - Host header validation is DISABLED (set allowed_hosts or GATEWAY_ALLOWED_HOSTS to enable)")
		})
	}

	portSet := make(map[string]bool)
	for _, p := range cfg.AllowedPorts {
		portSet[p] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// No allowlist = allow all
			if len(hostSet) == 0 {
				next.ServeHTTP(w, r)
				return
			}

			host := strings.ToLower(r.Host)
			if host == "" {
				// (#562 R321) emit-on-reject: the reject used to be silent
				// (zero slog in this file) - now host violations leave a
				// server-side trace even before the access log entry.
				slog.Warn("host validation reject: missing Host header",
					"remote_addr", r.RemoteAddr,
					"request_id", r.Header.Get("X-Request-ID"))
				WriteError(w, r, http.StatusBadRequest, "bad_request", "missing Host header")
				return
			}

			// Try exact match first
			if hostSet[host] {
				next.ServeHTTP(w, r)
				return
			}

			// Try with port stripped
			if cfg.AllowPortStripping {
				hostname := host
				port := ""
				if idx := strings.LastIndex(host, ":"); idx > 0 {
					hostname = host[:idx]
					port = host[idx+1:]
				}
				if hostSet[hostname] {
					// Check port if configured
					if len(portSet) == 0 || port == "" || portSet[port] {
						next.ServeHTTP(w, r)
						return
					}
				}
			}

			// (#562 R321) emit-on-reject (see missing-Host arm above).
			slog.Warn("host validation reject: Host not allowed",
				"host", host,
				"remote_addr", r.RemoteAddr,
				"request_id", r.Header.Get("X-Request-ID"))
			WriteError(w, r, http.StatusForbidden, "permission_denied", "Host not allowed")
		})
	}
}
