package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The code of the platform's sign-in sheet is posted by the app itself,
// which holds no token: the code and the PKCE challenge are what the request
// is worth. The path sits under the social prefix the gateway publishes for
// the browser flow; this pins that the POST and its JSON body are not
// stopped on the way.
func TestRouter_NativeSocialSignInIsAnonymous(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	body := `{"code":"c","client_id":"gcid_x","redirect_uri":"gg.ai.mingli:/oauth/callback",` +
		`"code_challenge":"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM","code_challenge_method":"S256"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "332f0d75-66df-48c5-8bb7-a50dc04e3962")
	w := httptest.NewRecorder()
	gw.Handler().ServeHTTP(w, req)
	if calls := backend.snapshot(); len(calls) != 1 || calls[0] != "POST /api/v1/auth/social/apple/native | authorization=absent" {
		t.Errorf("the native sign-in must reach the auth service without a token, got status %d and backend calls %v",
			w.Code, calls)
	}
}

// The form decoder is admitted for the provider's callback alone. The
// native sign-in is an app's JSON request and is held to that.
func TestRouter_NativeSocialSignInTakesJSONOnly(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native",
		strings.NewReader("code=c&state=s"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	gw.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a form body answered %d, want 415", w.Code)
	}
	if calls := backend.snapshot(); len(calls) != 0 {
		t.Errorf("a form body reached the auth service: %v", calls)
	}
}
