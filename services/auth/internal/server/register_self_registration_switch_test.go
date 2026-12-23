package server

// VirtualCourt integration fixes:
//   - the tenant self-registration switch (KB-270) had no consumer on the public
//     register endpoint, so "registration disabled" never disabled anything;
//   - a registration-config PUT whose body omits allowed_domains (nil slice ->
//     NULL) failed against the NOT NULL column with a 500.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeRegistrationConfig is an in-memory registrationConfigStore.
type fakeRegistrationConfig struct {
	cfg   *RegistrationConfig
	err   error
	saved *RegistrationConfig
}

func (f *fakeRegistrationConfig) Get(_ context.Context, _ string) (*RegistrationConfig, error) {
	return f.cfg, f.err
}

func (f *fakeRegistrationConfig) Upsert(_ context.Context, cfg *RegistrationConfig) error {
	f.saved = cfg
	return nil
}

func TestSelfRegistrationConfig_FailClosed(t *testing.T) {
	// The handler-level gate sits after the identity-pool/tenant checks, which
	// need a live Postgres, so the decision helper is pinned directly.
	cases := []struct {
		name string
		repo registrationConfigStore
		open bool
	}{
		{"no store => closed (default off)", nil, false},
		{"disabled => closed", &fakeRegistrationConfig{cfg: &RegistrationConfig{Enabled: false}}, false},
		{"lookup error => closed", &fakeRegistrationConfig{err: context.DeadlineExceeded}, false},
		{"nil config => closed", &fakeRegistrationConfig{}, false},
		{"enabled => open", &fakeRegistrationConfig{cfg: &RegistrationConfig{Enabled: true, AllowedDomains: []string{"corp.com"}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler()
			h.registrationConfigRepo = tc.repo
			cfg := h.selfRegistrationConfig(context.Background(), "11111111-1111-1111-1111-111111111111")
			if tc.open && cfg == nil {
				t.Fatal("enabled tenant must be open")
			}
			if !tc.open && cfg != nil {
				t.Fatalf("must fail closed, got %#v", cfg)
			}
		})
	}
}

func TestRegistrationConfig_IsDomainAllowed_CaseInsensitive(t *testing.T) {
	cfg := &RegistrationConfig{AllowedDomains: []string{"Example.COM"}}
	if !cfg.IsDomainAllowed("a@example.com") || !cfg.IsDomainAllowed("b@EXAMPLE.com") {
		t.Fatal("domain match must be case-insensitive")
	}
	if cfg.IsDomainAllowed("a@sub.example.com") || cfg.IsDomainAllowed("a@evil.com") || cfg.IsDomainAllowed("no-at-sign") {
		t.Fatal("must only accept exact listed domains")
	}
	if !(&RegistrationConfig{}).IsDomainAllowed("a@anywhere.net") {
		t.Fatal("empty allowlist must permit every domain")
	}
}

func TestRegistrationConfig_Update_OmittedAllowedDomains(t *testing.T) {
	fake := &fakeRegistrationConfig{}
	h := newTestHandler()
	h.registrationConfigRepo = fake
	body := `{"enabled":true,"default_role":"viewer","require_email_verification":true}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/registration/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	h.updateRegistrationConfig(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if fake.saved == nil || fake.saved.AllowedDomains == nil || len(fake.saved.AllowedDomains) != 0 {
		t.Fatalf("allowed_domains must be persisted as an empty array, got %#v", fake.saved)
	}
}
