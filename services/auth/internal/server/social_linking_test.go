package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	githubredis "github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/authprovider"
	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// linkingFormConnector is a connector that - like Sign in with Apple - is
// answered with a form POST and reads the first-authorisation name and email
// from that form.
type linkingFormConnector struct {
	fakeSocialConnector
	form    url.Values
	formErr error
}

func (c *linkingFormConnector) HandleFormCallback(_ context.Context, form url.Values, redirectURI string) (*social.UserInfo, error) {
	c.form = form
	c.cbState, c.cbRedirectURI = form.Get("state"), redirectURI
	if c.formErr != nil {
		return nil, c.formErr
	}
	info := *c.info
	var user struct {
		Name struct {
			FirstName string `json:"firstName"`
			LastName  string `json:"lastName"`
		} `json:"name"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal([]byte(form.Get("user")), &user); err == nil {
		info.Name = strings.TrimSpace(user.Name.FirstName + " " + user.Name.LastName)
		if info.Email == "" {
			info.Email = user.Email
		}
	}
	return &info, nil
}

// linkingAppleUser is what the fake Apple answers for a first authorisation.
const linkingAppleUser = `{"name":{"firstName":"Ada","lastName":"Lovelace"},"email":"ada@privaterelay.appleuser.com"}`

// linkingHarness is a Handler whose provider, config and ticket seams are
// replaced, plus what the seams recorded.
type linkingHarness struct {
	h        *Handler
	conn     social.Connector
	tenantID uuid.UUID

	ticketCalls  int
	ticketUser   uuid.UUID
	ticketTenant uuid.UUID

	created   []*social.UserInfo
	createErr error

	// page and pageHeader are the account-choice page of the last
	// choicePage call.
	page       string
	pageHeader http.Header
	bindCalls  []linkingBindCall
	bindReply  func(username, password, mfaCode string) (uuid.UUID, int, string)
}

type linkingBindCall struct {
	tenantID                    uuid.UUID
	username, password, mfaCode string
}

func newLinkingHarness(conn social.Connector, prompt bool) *linkingHarness {
	f := &linkingHarness{conn: conn, tenantID: uuid.New()}
	cfg := &socialLoginConfig{ClientID: "dev.ggid.auth.apple", AccountLinkingPrompt: prompt}
	f.h = &Handler{
		socialConfigLoader:     func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) { return cfg, nil },
		socialConnectorFactory: func(string, *socialLoginConfig) (social.Connector, error) { return f.conn, nil },
		socialTicketIssuer: func(_ context.Context, tenantID, userID uuid.UUID, _ []string) (string, error) {
			f.ticketCalls++
			f.ticketUser, f.ticketTenant = userID, tenantID
			return "ticket-123", nil
		},
		socialLegacyTokenIssuer: func(context.Context, uuid.UUID, uuid.UUID, string) (string, error) {
			return "legacy-jwt", nil
		},
		socialUserCreator: func(_ context.Context, _ uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
			f.created = append(f.created, info)
			if f.createErr != nil {
				return uuid.Nil, f.createErr
			}
			return uuid.New(), nil
		},
		socialLinkAuthenticator: func(_ context.Context, tenantID uuid.UUID, username, password, mfaCode string) (uuid.UUID, int, string) {
			f.bindCalls = append(f.bindCalls, linkingBindCall{tenantID, username, password, mfaCode})
			return f.bindReply(username, password, mfaCode)
		},
	}
	return f
}

func newLinkingFormHarness(prompt bool, info *social.UserInfo) *linkingHarness {
	return newLinkingHarness(&linkingFormConnector{fakeSocialConnector: fakeSocialConnector{
		authURL: "https://appleid.apple.com/auth/authorize",
		info:    info,
	}}, prompt)
}

func linkingAppleInfo() *social.UserInfo {
	return &social.UserInfo{Provider: "apple", ExternalID: "apple-sub-1", EmailVerified: true}
}

// start begins a sign-in and returns the state the connector was given.
func (f *linkingHarness) start(t *testing.T, oauth bool) string {
	t.Helper()
	target := "/api/v1/auth/social/apple"
	if oauth {
		target += "?" + socialStartQuery().Encode()
	} else {
		setSocialAllowlist(t)
		target += "?redirect_uri=" + url.QueryEscape("https://console.ggid.dev/auth/callback")
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("start: got status %d, want 302 (%s)", w.Code, w.Body.String())
	}
	switch c := f.conn.(type) {
	case *fakeSocialConnector:
		return c.gotState
	case *linkingFormConnector:
		return c.gotState
	}
	t.Fatalf("connector type %T records no state", f.conn)
	return ""
}

func linkingFormPost(state string) *http.Request {
	form := url.Values{"code": {"apple-code"}, "state": {state}, "user": {linkingAppleUser}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

var linkingStateRe = regexp.MustCompile(`data-state="([0-9a-f-]{36})"`)

// choicePage drives a sign-in up to the account-choice page and returns the
// linking state the page published.
func (f *linkingHarness) choicePage(t *testing.T, oauth bool) string {
	t.Helper()
	state := f.start(t, oauth)
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))
	if w.Code != http.StatusOK {
		t.Fatalf("callback: got status %d, want 200 with the choice page (%s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("callback: Content-Type = %q, want text/html", ct)
	}
	m := linkingStateRe.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatal("the choice page does not publish a state")
	}
	f.page = w.Body.String()
	f.pageHeader = w.Header()
	return m[1]
}

func linkingProvision(h *Handler, body any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, socialProvisionPath, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleSocialProvision(w, req)
	return w
}

func linkingRedirect(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("provision: got status %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var resp struct {
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Redirect == "" {
		t.Fatalf("provision: no redirect in the answer: %s", w.Body.String())
	}
	return resp.Redirect
}

// --- the callback as a form POST ---

func TestSocialCallback_FormPostHandsTheFormToTheConnector(t *testing.T) {
	f := newLinkingFormHarness(false, linkingAppleInfo())
	conn := f.conn.(*linkingFormConnector)
	state := f.start(t, true)

	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))

	if w.Code != http.StatusFound {
		t.Fatalf("callback: got status %d, want 302 (%s)", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); !strings.HasPrefix(loc, "/oauth/authorize?") {
		t.Fatalf("must continue to /oauth/authorize, got %q", loc)
	}
	if conn.form.Get("code") != "apple-code" || conn.form.Get("state") != state {
		t.Errorf("connector got code/state %q / %q from the form, want apple-code / %q", conn.form.Get("code"), conn.form.Get("state"), state)
	}
	if conn.cbRedirectURI != conn.gotRedirectURI {
		t.Errorf("exchange redirect URI = %q, want the one the sign-in started with (%q)", conn.cbRedirectURI, conn.gotRedirectURI)
	}
	if len(f.created) != 1 || f.created[0].Name != "Ada Lovelace" || f.created[0].Email != "ada@privaterelay.appleuser.com" {
		t.Fatalf("the first-authorisation name and email travel only in the form; provisioned %+v", f.created)
	}
	if f.ticketCalls != 1 {
		t.Fatalf("ticket calls = %d, want 1", f.ticketCalls)
	}
}

func TestSocialCallback_FormPostToAQueryOnlyConnector(t *testing.T) {
	// A connector without form support still gets its code and state when
	// the provider posts them instead of putting them in the query.
	f := newLinkingHarness(&fakeSocialConnector{info: linkingAppleInfo()}, false)
	conn := f.conn.(*fakeSocialConnector)
	state := f.start(t, true)

	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))

	if w.Code != http.StatusFound {
		t.Fatalf("callback: got status %d, want 302 (%s)", w.Code, w.Body.String())
	}
	if conn.cbState != state {
		t.Errorf("connector state = %q, want %q", conn.cbState, state)
	}
}

func TestSocialCallback_FormPostExchangeFailureIsNotASignIn(t *testing.T) {
	f := newLinkingFormHarness(false, linkingAppleInfo())
	f.conn.(*linkingFormConnector).formErr = errors.New("apple: invalid_grant")
	state := f.start(t, true)

	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))

	if w.Code != http.StatusBadGateway {
		t.Fatalf("callback: got status %d, want 502", w.Code)
	}
	if f.ticketCalls != 0 || len(f.created) != 0 {
		t.Fatalf("a failed exchange must not sign anyone in: tickets %d, users %d", f.ticketCalls, len(f.created))
	}
}

func TestSocialCallback_MethodsAndMissingParameters(t *testing.T) {
	f := newLinkingFormHarness(false, linkingAppleInfo())
	state := f.start(t, true)

	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, httptest.NewRequest(http.MethodPut, "/api/v1/auth/social/apple/callback?code=c&state="+state, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT callback: got %d, want 405", w.Code)
	}

	form := url.Values{"state": {state}}
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	f.h.handleSocialLogin(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("form without code: got %d, want 400", w.Code)
	}
	if f.ticketCalls != 0 {
		t.Fatalf("tickets issued = %d, want 0", f.ticketCalls)
	}
}

// --- the account-choice page ---

func TestSocialLinking_UnknownIdentityGetsTheChoicePage(t *testing.T) {
	info := linkingAppleInfo()
	info.Email = `ada"<x>"@example.com`
	f := newLinkingFormHarness(true, info)

	state := f.choicePage(t, true)

	if f.ticketCalls != 0 || len(f.created) != 0 {
		t.Fatalf("nothing may be signed in or created before the choice: tickets %d, users %d", f.ticketCalls, len(f.created))
	}
	st, ok := socialStates.Get(state)
	if !ok {
		t.Fatal("the published state has no entry")
	}
	// The parked identity carries the whole sign-in, so it ends where it
	// started whichever account is chosen.
	if st.PendingIdentity == nil || st.PendingIdentity.ExternalID != "apple-sub-1" || st.TenantID != f.tenantID ||
		st.OAuth == nil || st.OAuth.ClientID != testClientID || st.OAuth.CodeChallenge != testPKCEChallenge {
		t.Fatalf("parked state = %+v / oauth %+v", st.PendingIdentity, st.OAuth)
	}
	// The provider's text is page content and nothing else: an address
	// with markup in it must arrive escaped. (Inside the page's script the
	// provision path has its slashes escaped by the template engine, so
	// only its shape is checked.)
	for _, want := range []string{"data-tenant=\"" + f.tenantID.String() + "\"", "auth\\/social\\/provision", "first time", "ada&#34;"} {
		if !strings.Contains(f.page, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
	if strings.Contains(f.page, "<x>") {
		t.Error("the email is interpolated into the page unescaped")
	}
	if got := f.pageHeader.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestSocialLinking_CreateFinishesTheSignIn(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	state := f.choicePage(t, true)

	redirect := linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "create"}))

	if len(f.created) != 1 || f.created[0].ExternalID != "apple-sub-1" || f.created[0].Name != "Ada Lovelace" {
		t.Fatalf("create must provision exactly the identity that signed in, got %+v", f.created)
	}
	loc, err := url.Parse(redirect)
	if err != nil || loc.Path != "/oauth/authorize" {
		t.Fatalf("redirect = %q, want /oauth/authorize", redirect)
	}
	got := loc.Query()
	for name, want := range map[string]string{
		"client_id": testClientID, "redirect_uri": testAppRedirect,
		"code_challenge": testPKCEChallenge, "state": "app-state-1", "auth_ticket": "ticket-123",
	} {
		if got.Get(name) != want {
			t.Errorf("authorize %s = %q, want %q", name, got.Get(name), want)
		}
	}
	if f.ticketCalls != 1 || f.ticketUser == uuid.Nil {
		t.Fatalf("one ticket for the created user, got %d calls", f.ticketCalls)
	}

	// The state is single use: a replay must neither create nor sign in.
	w := linkingProvision(f.h, map[string]string{"state": state, "action": "create"})
	if w.Code != http.StatusBadRequest || len(f.created) != 1 || f.ticketCalls != 1 {
		t.Fatalf("replayed create: status %d, users %d, tickets %d; want 400 / 1 / 1", w.Code, len(f.created), f.ticketCalls)
	}
}

func TestSocialLinking_LegacyModeFinishesWithTheTokenInTheFragment(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	state := f.choicePage(t, false)

	redirect := linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "create"}))

	if want := "https://console.ggid.dev/auth/callback#access_token=legacy-jwt&token_type=Bearer&provider=apple"; redirect != want {
		t.Fatalf("redirect = %q, want %q", redirect, want)
	}
	if f.ticketCalls != 0 {
		t.Fatalf("legacy mode must not mint an OAuth ticket, got %d", f.ticketCalls)
	}
}

func TestSocialLinking_CreateFailureConsumesTheState(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.createErr = errors.New("identity service down")
	state := f.choicePage(t, true)

	w := linkingProvision(f.h, map[string]string{"state": state, "action": "create"})
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error_code":"server_error"`) {
		t.Fatalf("create against a failing identity service: got %d %s, want 500 server_error", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("no ticket without a user, got %d calls", f.ticketCalls)
	}
	if w := linkingProvision(f.h, map[string]string{"state": state, "action": "create"}); w.Code != http.StatusBadRequest {
		t.Fatalf("a retried create must be refused, got %d", w.Code)
	}
}

// The address belongs to an account already - one that has not verified it,
// or the provider has not, which is why the sign-in was not matched to that
// account. The page says so, in the reader's language, instead of "something
// went wrong": signing in to that account is what links.
func TestSocialLinking_AnAddressThatIsTakenIsSaidSo(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.createErr = errors.Join(service.ErrIdentityConflict)
	state := f.choicePage(t, true)

	w := linkingProvision(f.h, map[string]string{"state": state, "action": "create"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"error_code":"email_taken"`) {
		t.Fatalf("create for a taken address: got %d %s, want 409 email_taken", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("no account, no ticket; got %d calls", f.ticketCalls)
	}
	if w := linkingProvision(f.h, map[string]string{"state": state, "action": "create"}); w.Code != http.StatusBadRequest {
		t.Fatalf("a retried create must be refused, got %d", w.Code)
	}
	if !strings.Contains(f.page, "email_taken:") {
		t.Error("the page's script does not know the email_taken answer")
	}
	for _, lang := range []string{"en", "zh"} {
		if accountLinkingMessages[lang].ErrEmailTaken == "" {
			t.Errorf("no %s wording for a taken address", lang)
		}
	}
	// The page is rendered in English here, so that is the wording on it.
	if !strings.Contains(f.page, accountLinkingMessages["en"].ErrEmailTaken) {
		t.Error("the page does not carry the wording for a taken address")
	}
}

// Where the account-choice prompt is off, a sign-in that matches no account
// is provisioned without asking. An address that another account holds and
// never verified can be neither matched nor provisioned: that sign-in gets
// the choice all the same, instead of a server error.
func TestSocialLinking_WithoutThePromptATakenAddressStillGetsTheChoice(t *testing.T) {
	f := newLinkingFormHarness(false, linkingAppleInfo())
	f.createErr = errors.Join(service.ErrIdentityConflict)

	state := f.start(t, true)
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))

	if w.Code != http.StatusOK || !linkingStateRe.MatchString(w.Body.String()) {
		t.Fatalf("callback: got %d, want 200 with the account-choice page (%.200s)", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 || len(f.created) != 1 {
		t.Fatalf("tickets %d, attempts to create %d; want 0 / 1", f.ticketCalls, len(f.created))
	}
	// What the person decides next is answered as on any other choice page.
	state = linkingStateRe.FindStringSubmatch(w.Body.String())[1]
	if p := linkingProvision(f.h, map[string]string{"state": state, "action": "create"}); p.Code != http.StatusConflict {
		t.Fatalf("create: got %d, want 409", p.Code)
	}
}

// --- binding to an existing account ---

func TestSocialLinking_BindSignsInAsTheAuthenticatedAccount(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	account := uuid.New()
	f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return account, http.StatusOK, "" }
	state := f.choicePage(t, true)

	redirect := linkingRedirect(t, linkingProvision(f.h, map[string]string{
		"state": state, "action": "bind", "username": "ada", "password": "horse battery staple",
	}))

	if len(f.bindCalls) != 1 {
		t.Fatalf("the password must be checked exactly once, got %d calls", len(f.bindCalls))
	}
	call := f.bindCalls[0]
	if call.username != "ada" || call.password != "horse battery staple" || call.mfaCode != "" {
		t.Errorf("the login got %q / %q / %q", call.username, call.password, call.mfaCode)
	}
	// The tenant is the one the sign-in started for, read from the state,
	// not anything the browser claims.
	if call.tenantID != f.tenantID {
		t.Errorf("login tenant = %s, want %s", call.tenantID, f.tenantID)
	}
	if f.ticketCalls != 1 || f.ticketUser != account || f.ticketTenant != f.tenantID {
		t.Fatalf("the ticket must be for the authenticated account %s in tenant %s, got %d calls for %s in %s", account, f.tenantID, f.ticketCalls, f.ticketUser, f.ticketTenant)
	}
	if len(f.created) != 0 {
		t.Fatalf("binding must not create a user, got %d", len(f.created))
	}
	if !strings.Contains(redirect, "auth_ticket=ticket-123") {
		t.Fatalf("redirect = %q, want the authorize continuation with the ticket", redirect)
	}
}

func TestSocialLinking_BindFailuresKeepThePageUsable(t *testing.T) {
	account := uuid.New()
	cases := []struct {
		name       string
		status     int
		code       string
		wantStatus int
		wantCode   string
		wantMFA    bool
	}{
		{"wrong password", http.StatusUnauthorized, "invalid_credentials", http.StatusUnauthorized, "invalid_credentials", false},
		{"wrong code", http.StatusUnauthorized, "invalid_mfa", http.StatusUnauthorized, "invalid_mfa", false},
		{"code required", http.StatusForbidden, "mfa_required", http.StatusForbidden, "mfa_required", true},
		{"locked", http.StatusLocked, "account_locked", http.StatusLocked, "account_locked", false},
		{"too many", http.StatusTooManyRequests, "rate_limited", http.StatusTooManyRequests, "rate_limited", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newLinkingFormHarness(true, linkingAppleInfo())
			f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return uuid.Nil, c.status, c.code }
			state := f.choicePage(t, true)

			w := linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "ada", "password": "wrong"})
			if w.Code != c.wantStatus {
				t.Fatalf("got status %d, want %d (%s)", w.Code, c.wantStatus, w.Body.String())
			}
			var resp struct {
				Code        string `json:"error_code"`
				MFARequired bool   `json:"mfa_required"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("answer is not JSON: %v", err)
			}
			if resp.Code != c.wantCode || resp.MFARequired != c.wantMFA {
				t.Fatalf("error_code / mfa_required = %q / %v, want %q / %v", resp.Code, resp.MFARequired, c.wantCode, c.wantMFA)
			}
			if f.ticketCalls != 0 {
				t.Fatalf("a refused password must not sign anyone in, got %d tickets", f.ticketCalls)
			}

			// The person can retry on the same page, with the code where one
			// is required.
			f.bindReply = func(_, _, mfaCode string) (uuid.UUID, int, string) {
				if c.wantMFA != (mfaCode == "123456") {
					return uuid.Nil, http.StatusForbidden, "mfa_required"
				}
				return account, http.StatusOK, ""
			}
			body := map[string]string{"state": state, "action": "bind", "username": "ada", "password": "right"}
			if c.wantMFA {
				body["mfa_code"] = "123456"
			}
			linkingRedirect(t, linkingProvision(f.h, body))
			if f.ticketCalls != 1 || f.ticketUser != account {
				t.Fatalf("retry: tickets %d for %s, want 1 for %s", f.ticketCalls, f.ticketUser, account)
			}
		})
	}
}

func TestSocialLinking_ProvisionRejectsMalformedRequests(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return uuid.New(), http.StatusOK, "" }
	state := f.choicePage(t, true)

	get := httptest.NewRequest(http.MethodGet, socialProvisionPath, nil)
	w := httptest.NewRecorder()
	f.h.handleSocialProvision(w, get)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET provision: got %d, want 405", w.Code)
	}

	bad := httptest.NewRequest(http.MethodPost, socialProvisionPath, strings.NewReader("not json"))
	w = httptest.NewRecorder()
	f.h.handleSocialProvision(w, bad)
	if w.Code != http.StatusBadRequest {
		t.Errorf("non-JSON body: got %d, want 400", w.Code)
	}

	if w := linkingProvision(f.h, map[string]string{"state": uuid.NewString(), "action": "create"}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_state") {
		t.Errorf("unknown state: got %d %s, want 400 invalid_state", w.Code, w.Body.String())
	}
	if w := linkingProvision(f.h, map[string]string{"state": state, "action": "merge"}); w.Code != http.StatusBadRequest {
		t.Errorf("unknown action: got %d, want 400", w.Code)
	}

	// A state of an ordinary sign-in carries no pending identity.
	plain := f.start(t, true)
	if w := linkingProvision(f.h, map[string]string{"state": plain, "action": "create"}); w.Code != http.StatusBadRequest || len(f.created) != 0 {
		t.Fatalf("a non-linking state: got %d, users %d; want 400 / 0", w.Code, len(f.created))
	}
}

func TestSocialLinking_TheTenantComesFromTheStateNotTheRequest(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	other := uuid.New()
	f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return other, http.StatusOK, "" }
	state := f.choicePage(t, true)

	data, _ := json.Marshal(map[string]string{"state": state, "action": "bind", "username": "ada", "password": "pw"})
	req := httptest.NewRequest(http.MethodPost, socialProvisionPath, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	w := httptest.NewRecorder()
	f.h.handleSocialProvision(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("got %d (%s)", w.Code, w.Body.String())
	}
	if len(f.bindCalls) != 1 || f.bindCalls[0].tenantID != f.tenantID || f.ticketTenant != f.tenantID {
		t.Fatalf("login tenant %v / ticket tenant %s, want the sign-in's tenant %s", f.bindCalls, f.ticketTenant, f.tenantID)
	}
}

// --- the bind path runs the real password login ---

// linkingCredentialStore holds the one account the local provider knows.
type linkingCredentialStore struct {
	tenantID uuid.UUID
	cred     *authprovider.LocalCredential
}

func (s *linkingCredentialStore) GetCredentialByUsername(_ context.Context, tenantID uuid.UUID, username string) (*authprovider.LocalCredential, error) {
	if tenantID != s.tenantID || !strings.EqualFold(username, s.cred.Username) {
		return nil, errors.New("credential not found")
	}
	c := *s.cred
	return &c, nil
}

// linkingMFARepo answers the two repository calls the login path makes.
type linkingMFARepo struct {
	repository.MFADeviceRepository
	device   *domain.MFADevice
	consumed map[string]bool
}

func (r *linkingMFARepo) GetEnabledDevice(_ context.Context, tenantID, userID uuid.UUID) (*domain.MFADevice, error) {
	if tenantID == r.device.TenantID && userID == r.device.UserID {
		return r.device, nil
	}
	return nil, nil
}

func (r *linkingMFARepo) ConsumeTOTPCode(_ context.Context, _, _ uuid.UUID, code string, _ int64) (bool, error) {
	if r.consumed[code] {
		return false, nil
	}
	r.consumed[code] = true
	return true, nil
}

const (
	linkingTOTPSecret = "JBSWY3DPEHPK3PXP"
	linkingPassword   = "correct horse battery staple"
)

// useRealLogin replaces the bind seam with the production path: the ordinary
// login handler over a real AuthService (miniredis, the local credential
// provider, an in-memory identity client). It returns the account's id.
func (f *linkingHarness) useRealLogin(t *testing.T, username string, withMFA bool) uuid.UUID {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	userID := uuid.New()
	hash, err := ggidcrypto.HashPassword(linkingPassword)
	if err != nil {
		t.Fatal(err)
	}
	chain := authprovider.NewChain(authprovider.NewLocalProvider(&linkingCredentialStore{
		tenantID: f.tenantID,
		cred: &authprovider.LocalCredential{
			UserID: userID, Username: username, Email: username + "@example.com",
			Status: "active", PasswordHash: hash,
		},
	}))
	idc := service.NewNoopIdentityClient()
	idc.AddUser(&service.UserInfo{
		ID: userID, TenantID: f.tenantID, Username: username, Email: username + "@example.com",
		Status: "active", EmailVerified: true,
	})
	var mfaSvc *service.MFAService
	if withMFA {
		mfaSvc = service.NewMFAService(&linkingMFARepo{device: &domain.MFADevice{
			ID: uuid.New(), TenantID: f.tenantID, UserID: userID, Enabled: true, Secret: linkingTOTPSecret,
		}, consumed: map[string]bool{}})
	}
	f.h.socialLinkAuthenticator = nil
	f.h.rdb = rdb
	// The policy of a real deployment: five attempts before lockout, and
	// no login rate limit low enough to catch these few calls.
	cfg := conf.Default()
	cfg.RateLimit.LoginPerMinute = 60
	f.h.authSvc = service.NewAuthService(
		cfg,
		chain, nil, nil, nil, nil, service.NewRateLimiter(rdb), idc, mfaSvc,
	)
	return userID
}

func TestSocialLinking_BindRunsTheRealPasswordLogin(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	account := f.useRealLogin(t, "ada", false)
	state := f.choicePage(t, true)

	w := linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "ada", "password": "wrong password"})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"error_code":"invalid_credentials"`) {
		t.Fatalf("wrong password: got %d %s, want 401 invalid_credentials", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("a wrong password signed someone in: %d tickets", f.ticketCalls)
	}

	redirect := linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "ada", "password": linkingPassword}))
	if f.ticketCalls != 1 || f.ticketUser != account || f.ticketTenant != f.tenantID {
		t.Fatalf("the sign-in must continue as %s in tenant %s, got %d tickets for %s in %s", account, f.tenantID, f.ticketCalls, f.ticketUser, f.ticketTenant)
	}
	if !strings.Contains(redirect, "auth_ticket=") {
		t.Fatalf("redirect = %q: the sign-in must continue to /oauth/authorize with a ticket", redirect)
	}
}

func TestSocialLinking_BindAsksForTheAuthenticatorCode(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	account := f.useRealLogin(t, "ada", true)
	state := f.choicePage(t, true)
	bind := func(password, code string) *httptest.ResponseRecorder {
		return linkingProvision(f.h, map[string]string{
			"state": state, "action": "bind", "username": "ada", "password": password, "mfa_code": code,
		})
	}

	w := bind(linkingPassword, "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"mfa_required":true`) {
		t.Fatalf("password without a code: got %d %s, want 403 mfa_required", w.Code, w.Body.String())
	}

	w = bind(linkingPassword, "000000")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"error_code":"invalid_mfa"`) {
		t.Fatalf("wrong code: got %d %s, want 401 invalid_mfa", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("tickets issued before the code was proven: %d", f.ticketCalls)
	}

	code, err := totp.GenerateCode(linkingTOTPSecret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	linkingRedirect(t, bind(linkingPassword, code))
	if f.ticketCalls != 1 || f.ticketUser != account {
		t.Fatalf("after the code: tickets %d for %s, want 1 for %s", f.ticketCalls, f.ticketUser, account)
	}
}

func TestSocialLinking_BindRefusesALockedAccount(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.useRealLogin(t, "ada", false)
	for i := 0; i < f.h.authSvc.MaxLoginAttempts(); i++ {
		if err := f.h.authSvc.RecordFailedLogin(context.Background(), f.tenantID, "ada"); err != nil {
			t.Fatal(err)
		}
	}
	state := f.choicePage(t, true)

	w := linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "ada", "password": linkingPassword})
	if w.Code != http.StatusLocked || !strings.Contains(w.Body.String(), `"error_code":"account_locked"`) {
		t.Fatalf("locked account with the right password: got %d %s, want 423 account_locked", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("a locked account signed in: %d tickets", f.ticketCalls)
	}
}

func TestSocialProviderLabel(t *testing.T) {
	for in, want := range map[string]string{"apple": "Apple", "github": "GitHub", "okta": "Okta"} {
		if got := socialProviderLabel(in); got != want {
			t.Errorf("socialProviderLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
