package soar

import (
	"fmt"
	"net"
	"net/url"
)

// (#756 R495) validateSOCWebhookURL is the self-contained SSRF guard for
// notifySOC - mirrors the scheme/host checks of the server-side
// validateWebhookURL (alert_webhook_handler.go:173) without importing the
// server package (which would create an import cycle / layering break).
// Kept intentionally lighter than the full validator: the full
// inet_aton/DNS-rebind arsenal lives in the intake path; this is the
// dormant-leg defense-in-depth so a future mount cannot ship unguarded.
func validateSOCWebhookURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme %q not allowed (http/https only)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("missing host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("webhook target %s is not a public address", host)
		}
		return nil
	}
	// Hostname form: resolve and require at least one public address;
	// refuse when resolution yields only loopback/private (e.g. internal
	// service names like kubernetes.default.svc).
	addrs, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("cannot resolve webhook host: %w", err)
	}
	for _, ip := range addrs {
		if ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
			return nil
		}
	}
	return fmt.Errorf("webhook host %s resolves only to non-public addresses", host)
}
