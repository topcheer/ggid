package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#310 R127) regression: with AllowOpenRegistration=false the public
// /oauth/register endpoint must refuse - the config previously had zero
// consumers. Config is set explicitly: other tests may flip the global.
func TestDCR_Disabled_Rejected(t *testing.T) {
	dcrConfigMu.Lock()
	orig := *globalDynamicRegistrationConfig
	globalDynamicRegistrationConfig = &DynamicRegistrationConfig{
		AllowOpenRegistration: false,
		DefaultGrantTypes:     []string{"authorization_code", "refresh_token"},
		DefaultScopes:         []string{"openid", "profile"},
		ClientURIValidation:   true,
		LogoURIValidation:     true,
		MaxRedirectURIs:       5,
	}
	dcrConfigMu.Unlock()
	defer func() {
		dcrConfigMu.Lock()
		globalDynamicRegistrationConfig = &orig
		dcrConfigMu.Unlock()
	}()

	// AllowOpenRegistration=false returns before svc is touched - nil svc is safe.
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"x","redirect_uris":["https://a.example/cb"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	handleDCRRegister(nil, w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "operation_not_allowed") {
		t.Errorf("expected operation_not_allowed 400, got %d %s", w.Code, w.Body.String())
	}
}
