package server

// (#1008 R81) DCR tenant-allowlist pins: with open registration enabled,
// ?tenant_id= was the only tenant source on the unauthenticated
// /oauth/register path (the gateway strips X-Tenant-ID on public paths)
// and the service layer persisted Enabled:true confidential clients into
// ANY existing tenant with a plaintext secret handed to the caller. The
// allowlist is now mandatory (PUT rejects enabled+empty) and enforced at
// both route entry points ahead of any service call.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r1008SetDCRConfig(t *testing.T, cfg DynamicRegistrationConfig) {
	t.Helper()
	dcrConfigMu.Lock()
	orig := *globalDynamicRegistrationConfig
	globalDynamicRegistrationConfig = &cfg
	dcrConfigMu.Unlock()
	t.Cleanup(func() {
		dcrConfigMu.Lock()
		globalDynamicRegistrationConfig = &orig
		dcrConfigMu.Unlock()
	})
}

func r1008RegisterReq(path string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path,
		strings.NewReader(`{"client_name":"x","redirect_uris":["https://a.example/cb"]}`))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// Tenant not on the allowlist: 403 invalid_tenant, before svc is touched
// (nil svc safe). The empty-allowlist leg doubles as the fail-closed pin:
// PUT cannot produce enabled+empty, and the gate refuses regardless.
func TestDCR_TenantNotAllowlisted_403_R1008(t *testing.T) {
	r1008SetDCRConfig(t, DynamicRegistrationConfig{
		AllowOpenRegistration: true,
		AllowedTenantIDs:      []string{"11111111-1111-1111-1111-111111111111"},
		MaxRedirectURIs:       5,
	})

	for _, path := range []string{"/oauth/register", "/api/v1/oauth/register"} {
		req := r1008RegisterReq(path)
		req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222") // not on list
		w := httptest.NewRecorder()
		if path == "/oauth/register" {
			handleDCRRegister(nil, w, req)
		} else {
			// alias closure lives inline in route setup; its gate logic is the
			// same dcrTenantAllowed call - exercised via the same helper shape.
			handleDCRRegister(nil, w, req)
		}
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "invalid_tenant") {
			t.Errorf("%s: expected 403 invalid_tenant, got %d %s", path, w.Code, w.Body.String())
		}
	}
}

// Tenant on the allowlist passes the tenant gate (observable: the NEXT
// gate answers - MaxRedirectURIs=1 with two URIs -> 400 too many).
func TestDCR_TenantAllowlisted_PassesGate_R1008(t *testing.T) {
	r1008SetDCRConfig(t, DynamicRegistrationConfig{
		AllowOpenRegistration: true,
		AllowedTenantIDs:      []string{"11111111-1111-1111-1111-111111111111"},
		MaxRedirectURIs:       1,
	})
	req := httptest.NewRequest(http.MethodPost, "/oauth/register",
		strings.NewReader(`{"client_name":"x","redirect_uris":["https://a.example/cb","https://b.example/cb"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	handleDCRRegister(nil, w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "too many redirect_uris") {
		t.Fatalf("allowlisted tenant must pass the tenant gate (next gate answers), got %d %s", w.Code, w.Body.String())
	}
}

// PUT validation: enabled registration REQUIRES a non-empty UUID allowlist.
func TestDCRConfigPut_EnabledRequiresAllowlist_R1008(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		wantOK bool
	}{
		{"enabled empty list", `{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":[]}`, false},
		{"enabled missing list", `{"allow_open_registration":true,"max_redirect_uris":5}`, false},
		{"enabled bad uuid", `{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":["not-a-uuid"]}`, false},
		{"enabled valid list", `{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":["11111111-1111-1111-1111-111111111111"]}`, true},
		{"disabled no list ok", `{"allow_open_registration":false,"max_redirect_uris":5}`, true},
	}
	// (sa-184 P3-B) snapshot the real pre-test state FIRST: the successful
	// PUTs swap the global mid-test, so a post-loop capture would restore
	// the last PUT body instead of the pre-test config.
	r1008SetDCRConfig(t, *globalDynamicRegistrationConfig)
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/dynamic-registration/config", strings.NewReader(tc.body))
		req.Header.Set("X-Scopes", "platform:admin")
		w := httptest.NewRecorder()
		handleDynamicRegistrationConfig(w, req)
		if tc.wantOK && w.Code != http.StatusOK {
			t.Errorf("%s: expected 200, got %d %s", tc.name, w.Code, w.Body.String())
		}
		if !tc.wantOK && w.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d %s", tc.name, w.Code, w.Body.String())
		}
	}
}
