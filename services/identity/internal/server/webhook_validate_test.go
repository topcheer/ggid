package server

import "testing"

// (#195 R76) identity's audit-webhook create previously skipped the URL gate
// the audit service's own creator applies. These shapes must be rejected at
// entry, before any INSERT.
func TestValidateAuditWebhookURL(t *testing.T) {
	bad := []string{
		"", "not-a-url", "ftp://example.com/hook",
		"http://localhost:9090/hook", "http://127.0.0.1/hook", "http://[::1]/hook",
		"http://10.1.2.3/hook", "http://192.168.0.1/hook", "http://169.254.169.254/hook",
		"http://0.0.0.0/hook", "http://[::ffff:127.0.0.1]/hook",
	}
	for _, u := range bad {
		if err := validateAuditWebhookURL(u); err == nil {
			t.Errorf("expected rejection for %q, got nil", u)
		}
	}
	good := []string{"https://hooks.example.com/audit", "http://203.0.113.7/hook"}
	for _, u := range good {
		if err := validateAuditWebhookURL(u); err != nil {
			t.Errorf("expected acceptance for %q, got %v", u, err)
		}
	}
}
