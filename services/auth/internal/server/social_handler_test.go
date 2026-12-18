package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// Regression: TLS terminates at the gateway (which strips X-Forwarded-Proto),
// so r.TLS is nil in production. The callback must still be https or the IdP
// rejects it against its registered redirect URI.
func TestSocialCallbackURL_DefaultsToHTTPSBehindGateway(t *testing.T) {
	t.Setenv("SOCIAL_CALLBACK_BASE_URL", "")
	r := httptest.NewRequest(http.MethodGet, "http://auth.example.com/api/v1/auth/social/google", nil)
	r.TLS = nil // TLS terminated upstream

	got := socialCallbackURL(r, "google")
	want := "https://auth.example.com/api/v1/auth/social/google/callback"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSocialCallbackURL_PortStrippedForHostCheck(t *testing.T) {
	t.Setenv("SOCIAL_CALLBACK_BASE_URL", "")
	r := httptest.NewRequest(http.MethodGet, "http://auth.example.com:8443/api/v1/auth/social/google", nil)
	r.TLS = nil

	got := socialCallbackURL(r, "google")
	want := "https://auth.example.com:8443/api/v1/auth/social/google/callback"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSocialCallbackURL_LoopbackUsesHTTP(t *testing.T) {
	t.Setenv("SOCIAL_CALLBACK_BASE_URL", "")
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "dev.local:8080"} {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/x", nil)
		r.TLS = nil
		got := socialCallbackURL(r, "github")
		want := "http://" + host + "/api/v1/auth/social/github/callback"
		if got != want {
			t.Errorf("host %s: got %q, want %q", host, got, want)
		}
	}
}

func TestSocialCallbackURL_EnvOverrideWins(t *testing.T) {
	t.Setenv("SOCIAL_CALLBACK_BASE_URL", "https://sso.corp.example/")
	r := httptest.NewRequest(http.MethodGet, "http://10.0.0.5/x", nil)

	got := socialCallbackURL(r, "google")
	want := "https://sso.corp.example/api/v1/auth/social/google/callback"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Forgery resistance: a client-supplied X-Forwarded-Proto must not be needed
// and must not change the result (the public scheme derives from host only).
func TestSocialCallbackURL_IgnoresForwardedProtoHeader(t *testing.T) {
	t.Setenv("SOCIAL_CALLBACK_BASE_URL", "")
	r := httptest.NewRequest(http.MethodGet, "http://auth.example.com/x", nil)
	r.Header.Set("X-Forwarded-Proto", "http")
	if got := socialCallbackURL(r, "google"); got != "https://auth.example.com/api/v1/auth/social/google/callback" {
		t.Fatalf("forged header changed result: %q", got)
	}
}

func TestResolveSocialTenant(t *testing.T) {
	id := uuid.New()

	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Tenant-ID", id.String())
	if got, err := resolveSocialTenant(r); err != nil || got != id {
		t.Fatalf("header: got %v err %v", got, err)
	}

	r = httptest.NewRequest(http.MethodGet, "/x?tenant_id="+id.String(), nil)
	if got, err := resolveSocialTenant(r); err != nil || got != id {
		t.Fatalf("query: got %v err %v", got, err)
	}

	r = httptest.NewRequest(http.MethodGet, "/x", nil)
	if _, err := resolveSocialTenant(r); err == nil {
		t.Fatal("expected error for missing tenant")
	}

	r = httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Tenant-ID", "not-a-uuid")
	if _, err := resolveSocialTenant(r); err == nil {
		t.Fatal("expected error for invalid uuid")
	}
}

func TestParseSocialPath(t *testing.T) {
	provider, cb, err := parseSocialPath("/api/v1/auth/social/google")
	if err != nil || provider != "google" || cb != "" {
		t.Fatalf("login path: %q %q %v", provider, cb, err)
	}
	// callbackURI return is vestigial (always ""); provider is the first segment.
	provider, cb, err = parseSocialPath("/api/v1/auth/social/google/callback")
	if err != nil || provider != "google" || cb != "" {
		t.Fatalf("callback path: %q %q %v", provider, cb, err)
	}
	if _, _, err := parseSocialPath("/api/v1/auth/social/"); err == nil {
		t.Fatal("expected error for empty provider")
	}
	if _, _, err := parseSocialPath("/api/v1/other"); err == nil {
		t.Fatal("expected error for wrong prefix")
	}
}
