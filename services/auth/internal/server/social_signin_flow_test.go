package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/social"
	"github.com/google/uuid"
)

// fakeSocialConnector answers the two calls the social flow makes and records
// what it was called with.
type fakeSocialConnector struct {
	authURL string
	info    *social.UserInfo

	gotState, gotRedirectURI string
	cbState, cbRedirectURI   string
}

func (f *fakeSocialConnector) ID() string          { return "fake" }
func (f *fakeSocialConnector) DisplayName() string { return "Fake" }

func (f *fakeSocialConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	f.gotState, f.gotRedirectURI = state, redirectURI
	return f.authURL, nil
}

func (f *fakeSocialConnector) HandleCallback(_ context.Context, _, state, redirectURI string) (*social.UserInfo, error) {
	f.cbState, f.cbRedirectURI = state, redirectURI
	return f.info, nil
}

// socialFlow is a Handler whose social dependencies are replaced by seams,
// plus what the seams recorded.
type socialFlow struct {
	h         *Handler
	conn      *fakeSocialConnector
	tenantID  uuid.UUID
	userID    uuid.UUID
	provision *social.UserInfo

	ticketCalls  int
	ticketUser   uuid.UUID
	ticketTenant uuid.UUID
	ticketScopes []string

	legacyCalls int
}

// testPKCEChallenge is the S256 code_challenge of RFC 7636 appendix B.
const testPKCEChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

const (
	testAppRedirect = "com.example.app:/oauth2redirect"
	testClientID    = "gcid_public_app"
)

func newSocialFlow(t *testing.T) *socialFlow {
	t.Helper()
	f := &socialFlow{tenantID: uuid.New(), userID: uuid.New()}
	f.conn = &fakeSocialConnector{
		authURL: "https://idp.example/login?client=idp-client",
		info:    &social.UserInfo{Provider: "google", ExternalID: "ext-1", Email: "user@example.com", EmailVerified: true},
	}
	f.h = &Handler{
		socialConfigLoader: func(_ context.Context, _ uuid.UUID, _ string) (*socialLoginConfig, error) {
			return &socialLoginConfig{ClientID: "idp-client"}, nil
		},
		socialConnectorFactory: func(string, *socialLoginConfig) (social.Connector, error) { return f.conn, nil },
		socialUserProvisioner: func(_ context.Context, _ uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
			f.provision = info
			return f.userID, nil
		},
		socialTicketIssuer: func(_ context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error) {
			f.ticketCalls++
			f.ticketUser, f.ticketTenant, f.ticketScopes = userID, tenantID, scopes
			return "ticket-123", nil
		},
		socialLegacyTokenIssuer: func(_ context.Context, _, _ uuid.UUID, _ string) (string, error) {
			f.legacyCalls++
			return "legacy-jwt", nil
		},
	}
	return f
}

// serve drives the handler the way the mux does: one prefix route serves both
// halves of the flow.
func (f *socialFlow) serve(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	return w
}

func socialStartQuery() url.Values {
	q := url.Values{}
	q.Set("redirect_uri", testAppRedirect)
	q.Set("client_id", testClientID)
	q.Set("code_challenge", testPKCEChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", "app-state-1")
	q.Set("nonce", "nonce-1")
	q.Set("scope", "openid profile offline_access")
	return q
}

func setSocialAllowlist(t *testing.T) {
	t.Helper()
	t.Setenv("CONSOLE_BASE_URL", "https://console.ggid.dev")
	t.Setenv("GGID_ALLOWED_REDIRECT_DOMAINS", "console.ggid.dev,liop.dev")
}

// Legacy mode (no client_id) sends the browser to redirect_uri with the token
// in the fragment, so the destination has to pass the allowlist.
func TestSocialLogin_LegacyModeChecksRedirectURIAgainstAllowlist(t *testing.T) {
	setSocialAllowlist(t)
	cases := []struct {
		name      string
		redirect  string
		wantState int
	}{
		{"console origin", "https://console.ggid.dev/auth/callback", http.StatusFound},
		{"second allowlisted domain", "https://liop.dev/auth/callback", http.StatusFound},
		{"loopback development", "http://localhost:3000/auth/callback", http.StatusFound},
		{"no destination (console callback page)", "", http.StatusFound},
		{"not allowlisted", "https://evil.example/auth/callback", http.StatusBadRequest},
		{"plain http on an allowlisted host", "http://console.ggid.dev/auth/callback", http.StatusBadRequest},
		{"allowlisted host as a suffix", "https://console.ggid.dev.evil.example/cb", http.StatusBadRequest},
		{"relative path", "/auth/callback", http.StatusBadRequest},
		{"javascript URI", "javascript:alert(1)", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSocialFlow(t)
			q := url.Values{}
			if tc.redirect != "" {
				q.Set("redirect_uri", tc.redirect)
			}
			w := f.serve(t, "/api/v1/auth/social/google?"+q.Encode())
			if w.Code != tc.wantState {
				t.Fatalf("redirect_uri %q: got status %d, want %d (%s)", tc.redirect, w.Code, tc.wantState, w.Body.String())
			}
			if tc.wantState == http.StatusFound && w.Header().Get("Location") != f.conn.authURL {
				t.Fatalf("must redirect to the provider, got %q", w.Header().Get("Location"))
			}
		})
	}
}

// OAuth mode never sends the browser to redirect_uri from this endpoint
// (/oauth/authorize checks it against the client's registration), so a native
// app's private-use URI and a non-allowlisted https origin are both started.
func TestSocialLogin_OAuthModeStartsForClientRegisteredRedirects(t *testing.T) {
	setSocialAllowlist(t)
	for _, redirect := range []string{testAppRedirect, "https://app.example/not-allowlisted/callback", "https://liop.dev/mingli/ggid-callback"} {
		f := newSocialFlow(t)
		q := socialStartQuery()
		q.Set("redirect_uri", redirect)
		w := f.serve(t, "/api/v1/auth/social/google?"+q.Encode())
		if w.Code != http.StatusFound || w.Header().Get("Location") != f.conn.authURL {
			t.Fatalf("redirect_uri %q: OAuth mode must start (302 to the provider), got %d %q", redirect, w.Code, w.Header().Get("Location"))
		}
		st, ok := socialStates.Get(f.conn.gotState)
		if !ok {
			t.Fatalf("the state the provider gets back must be stored")
		}
		if st.OAuth == nil {
			t.Fatalf("the state entry must carry the authorize parameters")
		}
		want := socialStartQuery()
		want.Set("redirect_uri", redirect)
		for name, got := range map[string]string{
			"client_id": st.OAuth.ClientID, "redirect_uri": st.OAuth.RedirectURI,
			"code_challenge": st.OAuth.CodeChallenge, "code_challenge_method": st.OAuth.CodeChallengeMethod,
			"state": st.OAuth.State, "nonce": st.OAuth.Nonce, "scope": st.OAuth.Scope,
		} {
			if got != want.Get(name) {
				t.Errorf("%s stored as %q, want %q", name, got, want.Get(name))
			}
		}
		if st.TenantID != f.tenantID || st.Provider != "google" {
			t.Errorf("state bound to tenant %s provider %q, want %s and google", st.TenantID, st.Provider, f.tenantID)
		}
		// The provider must send the browser back to the auth service's own
		// callback, never to the app's redirect URI.
		if u, err := url.Parse(f.conn.gotRedirectURI); err != nil || u.Path != "/api/v1/auth/social/google/callback" {
			t.Errorf("provider callback URI = %q, want the auth service's own callback", f.conn.gotRedirectURI)
		}
	}
}

// OAuth mode validates what can be validated before the user is sent to the
// provider; everything else is the authorize endpoint's call.
func TestSocialLogin_OAuthModeRejectsMalformedRequests(t *testing.T) {
	setSocialAllowlist(t)
	cases := []struct {
		name   string
		mutate func(q url.Values)
	}{
		{"missing redirect_uri", func(q url.Values) { q.Del("redirect_uri") }},
		{"relative redirect_uri", func(q url.Values) { q.Set("redirect_uri", "/callback") }},
		{"redirect_uri with a fragment", func(q url.Values) { q.Set("redirect_uri", "com.example.app:/cb#frag") }},
		{"missing code_challenge", func(q url.Values) { q.Del("code_challenge") }},
		{"code_challenge_method plain", func(q url.Values) { q.Set("code_challenge_method", "plain") }},
		{"missing code_challenge_method", func(q url.Values) { q.Del("code_challenge_method") }},
		{"short code_challenge", func(q url.Values) { q.Set("code_challenge", "abc") }},
		{"code_challenge with padding", func(q url.Values) { q.Set("code_challenge", testPKCEChallenge+"=") }},
		{"client_id with whitespace", func(q url.Values) { q.Set("client_id", "gcid public") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSocialFlow(t)
			q := socialStartQuery()
			tc.mutate(q)
			w := f.serve(t, "/api/v1/auth/social/google?"+q.Encode())
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got status %d, want 400 (%s)", w.Code, w.Body.String())
			}
			if f.conn.gotState != "" {
				t.Fatal("the user must not be sent to the provider")
			}
		})
	}
}

// OAuth mode, second half: the provider callback provisions the user, mints a
// ticket for that user and sends the browser to /oauth/authorize with the
// authorize parameters the app sent at the start.
func TestSocialCallback_OAuthModeRedirectsToAuthorizeWithTicket(t *testing.T) {
	f := newSocialFlow(t)
	q := socialStartQuery()
	if w := f.serve(t, "/api/v1/auth/social/google?"+q.Encode()); w.Code != http.StatusFound {
		t.Fatalf("start: got status %d, want 302", w.Code)
	}
	state := f.conn.gotState

	w := f.serve(t, "/api/v1/auth/social/google/callback?code=provider-code&state="+url.QueryEscape(state))
	if w.Code != http.StatusFound {
		t.Fatalf("callback: got status %d, want 302 (%s)", w.Code, w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("Location %q: %v", w.Header().Get("Location"), err)
	}
	if loc.Host != "" || loc.Path != "/oauth/authorize" {
		t.Fatalf("must redirect to /oauth/authorize on this host, got %q", w.Header().Get("Location"))
	}
	got := loc.Query()
	for name, want := range map[string]string{
		"response_type": "code", "client_id": testClientID, "redirect_uri": testAppRedirect,
		"code_challenge": testPKCEChallenge, "code_challenge_method": "S256",
		"state": "app-state-1", "nonce": "nonce-1", "scope": "openid profile offline_access",
		"auth_ticket": "ticket-123",
	} {
		if got.Get(name) != want {
			t.Errorf("authorize %s = %q, want %q", name, got.Get(name), want)
		}
	}
	if f.ticketCalls != 1 || f.ticketUser != f.userID {
		t.Fatalf("exactly one ticket for the provisioned user, got %d calls for %s (want %s)", f.ticketCalls, f.ticketUser, f.userID)
	}
	// The ticket is bound to the tenant the sign-in was started for (kept in
	// the state entry), which /oauth/authorize checks against the client's.
	if f.ticketTenant != f.tenantID {
		t.Errorf("ticket tenant = %s, want %s", f.ticketTenant, f.tenantID)
	}
	if strings.Join(f.ticketScopes, " ") != "openid profile offline_access" {
		t.Errorf("ticket scopes = %v", f.ticketScopes)
	}
	if f.legacyCalls != 0 {
		t.Errorf("OAuth mode must not mint a legacy fragment token")
	}
	if f.conn.cbState != state || f.conn.cbRedirectURI != f.conn.gotRedirectURI {
		t.Errorf("connector exchange state/redirect = %q / %q, want %q / %q", f.conn.cbState, f.conn.cbRedirectURI, state, f.conn.gotRedirectURI)
	}

	// The state is single-use.
	for name, state := range map[string]string{"replayed": state, "unknown": uuid.NewString()} {
		w := f.serve(t, "/api/v1/auth/social/google/callback?code=provider-code&state="+url.QueryEscape(state))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s state: got status %d, want 400", name, w.Code)
		}
	}
	if f.ticketCalls != 1 {
		t.Fatalf("no ticket may be minted for an invalid state, got %d calls in total", f.ticketCalls)
	}
}

// A state started for one provider must not be finished on another provider's
// callback URL.
func TestSocialCallback_RejectsProviderMismatch(t *testing.T) {
	f := newSocialFlow(t)
	q := socialStartQuery()
	if w := f.serve(t, "/api/v1/auth/social/google?"+q.Encode()); w.Code != http.StatusFound {
		t.Fatalf("start: got status %d, want 302", w.Code)
	}
	w := f.serve(t, "/api/v1/auth/social/github/callback?code=provider-code&state="+url.QueryEscape(f.conn.gotState))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400", w.Code)
	}
	if f.ticketCalls != 0 || f.legacyCalls != 0 {
		t.Fatal("nothing may be issued on a provider mismatch")
	}
}

// Legacy mode, second half: the browser goes to the validated redirect_uri
// (the console callback page when the caller sent none) with the token in the
// fragment - and never to the API host's relative /auth/callback.
func TestSocialCallback_LegacyModeRedirectsToValidatedDestination(t *testing.T) {
	setSocialAllowlist(t)
	for _, tc := range []struct{ name, redirect, wantBase string }{
		{"caller's destination", "https://console.ggid.dev/auth/callback", "https://console.ggid.dev/auth/callback"},
		{"no destination", "", "https://console.ggid.dev/auth/callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSocialFlow(t)
			target := "/api/v1/auth/social/google"
			if tc.redirect != "" {
				target += "?redirect_uri=" + url.QueryEscape(tc.redirect)
			}
			if w := f.serve(t, target); w.Code != http.StatusFound {
				t.Fatalf("start: got status %d, want 302", w.Code)
			}
			w := f.serve(t, "/api/v1/auth/social/google/callback?code=provider-code&state="+url.QueryEscape(f.conn.gotState))
			if w.Code != http.StatusFound {
				t.Fatalf("callback: got status %d, want 302 (%s)", w.Code, w.Body.String())
			}
			want := tc.wantBase + "#access_token=legacy-jwt&token_type=Bearer&provider=google"
			if got := w.Header().Get("Location"); got != want {
				t.Fatalf("Location = %q, want %q", got, want)
			}
			if f.legacyCalls != 1 || f.ticketCalls != 0 {
				t.Fatalf("legacy token minted %d times, ticket %d times; want 1 and 0", f.legacyCalls, f.ticketCalls)
			}
		})
	}
}

func TestSocialLegacyRedirectURL(t *testing.T) {
	t.Setenv("CONSOLE_BASE_URL", "https://console.ggid.dev/")
	if got := socialLegacyRedirectURL("https://liop.dev/cb", "tok", "github"); got != "https://liop.dev/cb#access_token=tok&token_type=Bearer&provider=github" {
		t.Errorf("caller's destination: %q", got)
	}
	if got := socialLegacyRedirectURL("", "tok", "google"); got != "https://console.ggid.dev/auth/callback#access_token=tok&token_type=Bearer&provider=google" {
		t.Errorf("default destination: %q", got)
	}
	t.Setenv("CONSOLE_BASE_URL", "")
	if got := socialLegacyRedirectURL("", "tok", "google"); got != "/auth/callback#access_token=tok&token_type=Bearer&provider=google" {
		t.Errorf("without CONSOLE_BASE_URL: %q", got)
	}
}

func TestParseSocialOAuthParams(t *testing.T) {
	if p, err := parseSocialOAuthParams(url.Values{"redirect_uri": {"https://app.example/cb"}}); p != nil || err != nil {
		t.Fatalf("no client_id is the legacy flow: p=%v err=%v", p, err)
	}
	q := socialStartQuery()
	p, err := parseSocialOAuthParams(q)
	if err != nil {
		t.Fatalf("valid request: %v", err)
	}
	if p.ClientID != testClientID || p.CodeChallenge != testPKCEChallenge || p.CodeChallengeMethod != "S256" ||
		p.State != "app-state-1" || p.Nonce != "nonce-1" || p.Scope != "openid profile offline_access" {
		t.Errorf("parsed %+v", *p)
	}
	if p.RedirectURI != "" {
		t.Errorf("redirect_uri is validated by the caller, not here: %q", p.RedirectURI)
	}
}

func TestSocialAuthorizeURL(t *testing.T) {
	p := &socialOAuthParams{
		ClientID: "gcid_x", RedirectURI: "https://app.example/cb?a=1&b=2", CodeChallenge: testPKCEChallenge,
		CodeChallengeMethod: "S256", State: "s t&te", Nonce: "n-1", Scope: "openid profile",
	}
	loc, err := url.Parse(socialAuthorizeURL(p, "tick&et"))
	if err != nil {
		t.Fatal(err)
	}
	got := loc.Query()
	for name, want := range map[string]string{
		"response_type": "code", "client_id": "gcid_x", "redirect_uri": "https://app.example/cb?a=1&b=2",
		"code_challenge": testPKCEChallenge, "code_challenge_method": "S256",
		"state": "s t&te", "nonce": "n-1", "scope": "openid profile", "auth_ticket": "tick&et",
	} {
		if got.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, got.Get(name), want)
		}
	}
	// Optional parameters are omitted, not sent empty.
	loc, _ = url.Parse(socialAuthorizeURL(&socialOAuthParams{ClientID: "c", RedirectURI: "r", CodeChallenge: "x", CodeChallengeMethod: "S256"}, "t"))
	for _, name := range []string{"state", "nonce", "scope"} {
		if _, ok := loc.Query()[name]; ok {
			t.Errorf("%s must be omitted when empty", name)
		}
	}
}

// The Auth0 Lock compatible /authorize hands back the social start URL with
// the same parameters, so a Lock client that sends client_id + PKCE gets a
// code too.
func TestLockAuthorize_SocialRedirectToCarriesAuthorizeParams(t *testing.T) {
	f := newSocialFlow(t)
	redirect := "https://app.example/cb?a=1&b=2"
	serve := func(query url.Values) url.Values {
		t.Helper()
		w := httptest.NewRecorder()
		f.h.authorize(w, httptest.NewRequest(http.MethodGet, "/authorize?"+query.Encode(), nil))
		if w.Code != http.StatusOK {
			t.Fatalf("got status %d, want 200 (%s)", w.Code, w.Body.String())
		}
		var body struct {
			RedirectTo string `json:"redirect_to"`
			ClientID   string `json:"client_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v (%s)", err, w.Body.String())
		}
		u, err := url.Parse(body.RedirectTo)
		if err != nil {
			t.Fatalf("redirect_to %q: %v", body.RedirectTo, err)
		}
		if u.Path != "/api/v1/auth/social/google" {
			t.Fatalf("redirect_to path = %q", u.Path)
		}
		if body.ClientID != testClientID {
			t.Errorf("client_id = %q", body.ClientID)
		}
		return u.Query()
	}

	q := socialStartQuery()
	q.Set("redirect_uri", redirect)
	q.Set("connection", "google")
	got := serve(q)
	for name, want := range map[string]string{
		"redirect_uri": redirect, "client_id": testClientID, "code_challenge": testPKCEChallenge,
		"code_challenge_method": "S256", "state": "app-state-1", "nonce": "nonce-1", "scope": "openid profile offline_access",
	} {
		if got.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, got.Get(name), want)
		}
	}

	// Without client_id it is the legacy flow: only the destination travels.
	got = serve(url.Values{"connection": {"google"}, "client_id": {testClientID}, "redirect_uri": {redirect}})
	for _, name := range []string{"code_challenge", "state", "nonce", "scope"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s must be omitted when the Lock client sent none", name)
		}
	}
	if got.Get("redirect_uri") != redirect || got.Get("client_id") != testClientID {
		t.Errorf("legacy redirect_to query = %v", got)
	}
}
