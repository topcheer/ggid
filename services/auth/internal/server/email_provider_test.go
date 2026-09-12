package server

import (
	"strings"
	"testing"
)

func TestEmailRepo_NilPool(t *testing.T) {
	repo := newEmailRepo(nil)
	if repo.config.Provider != "smtp" {
		t.Error("default provider should be smtp")
	}
	if repo.config.Port != 587 {
		t.Error("default port should be 587")
	}
}

func TestRenderTemplate_EmailVerification(t *testing.T) {
	repo := newEmailRepo(nil)
	body := repo.renderTemplate(&EmailMessage{
		Template: "email_verification",
		Data:     map[string]string{"base_url": "https://app.ggid.io", "token": "abc123"},
	})
	if !contains(body, "verify-email") {
		t.Error("should contain verify link")
	}
	if !contains(body, "abc123") {
		t.Error("should contain token")
	}
}

func TestRenderTemplate_PasswordReset(t *testing.T) {
	repo := newEmailRepo(nil)
	body := repo.renderTemplate(&EmailMessage{
		Template: "password_reset",
		Data:     map[string]string{"base_url": "https://app.ggid.io", "token": "xyz789"},
	})
	if !contains(body, "reset-password") {
		t.Error("should contain reset link")
	}
	if !contains(body, "xyz789") {
		t.Error("should contain token")
	}
}

func TestRenderTemplate_BreachNotification(t *testing.T) {
	repo := newEmailRepo(nil)
	body := repo.renderTemplate(&EmailMessage{
		Template: "breach_notification",
		Data:     map[string]string{"message": "Suspicious login detected"},
	})
	if !contains(body, "Suspicious login") {
		t.Error("should contain breach message")
	}
}

func TestRenderTemplate_Default(t *testing.T) {
	repo := newEmailRepo(nil)
	body := repo.renderTemplate(&EmailMessage{
		Data: map[string]string{"body": "Hello world"},
	})
	if !contains(body, "Hello world") {
		t.Error("should contain body")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsSubstr(s, substr))
}

func containsSubstr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// (#567 R323) RFC822 header sanitation + escaped email body regression.
func TestSanitizeEmailHeader_CRLF_R323(t *testing.T) {
	got := sanitizeEmailHeader("a@b.com\r\nBcc: victim@evil.com")
	if got != "a@b.comBcc: victim@evil.com" {
		t.Fatalf("CRLF not stripped: %q (#567 R323)", got)
	}
	for _, in := range []string{"x\rz", "x\nz", "x\r\nz"} {
		if g := sanitizeEmailHeader(in); strings.ContainsAny(g, "\r\n") {
			t.Fatalf("residual CR/LF in %q -> %q (#567 R323)", in, g)
		}
	}
	if g := sanitizeEmailHeader("clean@sub.domain"); g != "clean@sub.domain" {
		t.Fatalf("clean header mutated: %q (#567 R323)", g)
	}
}

// (#567 R323) renderEmailBody must escape - Template/Subject reach a
// text/html wire format unescaped otherwise.
func TestRenderEmailBody_Escapes_R323(t *testing.T) {
	if got := renderEmailBody(EmailMessage{Template: "<script>alert(1)</script>"}); strings.Contains(got, "<script>") {
		t.Fatalf("Template unescaped: %q (#567 R323)", got)
	}
	if got := renderEmailBody(EmailMessage{Subject: "<img src=x onerror=alert(1)>"}); strings.Contains(got, "<img") {
		t.Fatalf("Subject unescaped: %q (#567 R323)", got)
	}
}
