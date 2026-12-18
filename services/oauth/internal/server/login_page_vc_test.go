package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// VirtualCourt fixes on the hosted login page.
// 1) A tenant with self-registration enabled gets a "注册" link that carries the
// authorize request as next= (without stale credentials).
// 2) Password login handles the MFA step instead of bouncing on ?user_id=
// (which the authorize endpoint ignores, an endless login loop).

func TestLoginPage_RegistrationLinkGatedByTenantConfig(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	url := "/oauth/authorize?client_id=gcid_vc&redirect_uri=https%3A%2F%2Fapp.example.com%2Fcb&state=s1&user_id=stale-user&auth_ticket=stale-ticket"

	render := func(enabled bool) string {
		rec := httptest.NewRecorder()
		renderDynamicLoginPage(rec, httptest.NewRequest(http.MethodGet, url, nil), tenant, []string{"password"}, "https://auth.example.com", enabled)
		return rec.Body.String()
	}

	open := render(true)
	wantPrefix := `href="/register?tenant_id=11111111-1111-1111-1111-111111111111&amp;next=%2Foauth%2Fauthorize%3Fclient_id%3Dgcid_vc`
	if !strings.Contains(open, wantPrefix) {
		t.Fatalf("registration link missing or malformed; want prefix %s", wantPrefix)
	}
	for _, stale := range []string{"stale-ticket", "stale-user"} {
		if strings.Contains(open, stale) {
			t.Errorf("next= must not forward the consumed credential %q", stale)
		}
	}
	if !strings.Contains(open, `state%3Ds1`) {
		t.Error("next= must preserve the OAuth state parameter")
	}

	closed := render(false)
	if strings.Contains(closed, "/register?") {
		t.Fatal("registration link must be hidden when the tenant has self-registration disabled")
	}
	if !strings.Contains(closed, `id="pwForm"`) {
		t.Fatal("password form must still render")
	}
}

func TestLoginPage_PasswordFlowHasMFAStepNoUserIDFallback(t *testing.T) {
	rec := httptest.NewRecorder()
	renderDynamicLoginPage(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=gcid_vc", nil),
		uuid.MustParse("11111111-1111-1111-1111-111111111111"), []string{"password"}, "https://auth.example.com", false)
	page := rec.Body.String()

	if !strings.Contains(page, `id="pwMfa"`) || !strings.Contains(page, "mfa_code") {
		t.Error("password tab must offer the MFA code step (mfa_code on verify)")
	}
	if strings.Contains(page, "redirectWithParam('user_id'") {
		t.Error("the ?user_id= fallback loop must be gone")
	}
	if strings.Count(page, `id="pwForm"`) != 1 || !strings.Contains(page, `redirectWithParam('auth_ticket'`) {
		t.Error("password form / auth_ticket redirect must remain intact")
	}
}

func TestValidateAuthMethods(t *testing.T) {
	if _, ok := validateAuthMethods(nil); !ok {
		t.Error("absent list must be accepted (falls back to password)")
	}
	if _, ok := validateAuthMethods([]string{"password", "passkey", "sms_otp", "email_otp"}); !ok {
		t.Error("the four supported methods must be accepted")
	}
	for _, bad := range [][]string{{"totp"}, {"Password"}, {"password", "password"}, {"password", "passkey", "sms_otp", "email_otp", "passkey"}} {
		if msg, ok := validateAuthMethods(bad); ok {
			t.Errorf("%v must be rejected", bad)
		} else if msg == "" {
			t.Errorf("%v: rejection must carry a message", bad)
		}
	}
}
