package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// nativeConnector is a connector that - like Sign in with Apple on iOS -
// is handed the code the platform's sign-in sheet returned, issued for an
// App ID. It records what it was called with.
type nativeConnector struct {
	fakeSocialConnector
	info *social.UserInfo
	err  error

	code, appID, userJSON string
	calls                 int

	// tokens is what HandleNativeCodeWithTokens hands out with the identity.
	// All of the rest belong to the proof of an account deletion, which takes
	// the Apple authorization back: revokeErr is what RevokeRefreshToken
	// answers; revokeHang makes it not answer until the caller gives up.
	// revokeHook is told of each call at its start, and revokeEnded of how a
	// call that hung ended - a test waits on them for asking that goes on in
	// the background, where reading a field would race with it.
	tokens                      *social.Tokens
	revokeErr                   error
	revokeHang                  bool
	revokeHook                  func(calls int)
	revokeEnded                 func(calls int, err error)
	revokeCalls                 int
	revokedToken, revokedClient string
}

func (c *nativeConnector) HandleNativeCode(ctx context.Context, code, appID, userJSON string) (*social.UserInfo, error) {
	info, _, err := c.HandleNativeCodeWithTokens(ctx, code, appID, userJSON)
	return info, err
}

func (c *nativeConnector) HandleNativeCodeWithTokens(_ context.Context, code, appID, userJSON string) (*social.UserInfo, *social.Tokens, error) {
	c.calls++
	c.code, c.appID, c.userJSON = code, appID, userJSON
	if c.err != nil {
		return nil, nil, c.err
	}
	return c.info, c.tokens, nil
}

func (c *nativeConnector) RevokeRefreshToken(ctx context.Context, refreshToken, clientID string) error {
	c.revokeCalls++
	c.revokedToken, c.revokedClient = refreshToken, clientID
	if c.revokeHook != nil {
		c.revokeHook(c.revokeCalls)
	}
	if c.revokeHang {
		<-ctx.Done()
		err := ctx.Err()
		if c.revokeEnded != nil {
			c.revokeEnded(c.revokeCalls, err)
		}
		return err
	}
	return c.revokeErr
}

// nativeHarness is a Handler whose provider, config and ticket seams are
// replaced, plus what the seams recorded. nativeApps is the connector's
// client-to-App-ID map; provision is what jitProvisionUser answers.
type nativeHarness struct {
	h        *Handler
	conn     *nativeConnector
	tenantID uuid.UUID

	ticketCalls  int
	ticketUser   uuid.UUID
	ticketTenant uuid.UUID
	ticketScopes []string

	provisioned *social.UserInfo
	created     *social.UserInfo
}

const (
	nativeAppID    = "gg.ai.mingli"
	nativeTicket   = "ticket-native-1"
	nativeAppleSub = "apple-native-sub-1"
)

func nativeAppleInfo() *social.UserInfo {
	return &social.UserInfo{
		Provider: "apple", ExternalID: nativeAppleSub,
		Email: "ada@privaterelay.appleid.com", EmailVerified: true,
		Name: "Ada Lovelace",
	}
}

// newNativeHarness builds the harness. nativeApps is the connector's map
// from OAuth client to App ID. provision is what the JIT provisioner answers
// when the identity is settled without a choice; nil leaves the DB-backed
// path, which - as the handler tells production from tests by that seam -
// is what a prompt-on sign-in needs: with no database it resolves nobody.
func newNativeHarness(nativeApps map[string]string, prompt bool, provision func(uuid.UUID) (uuid.UUID, error)) *nativeHarness {
	f := &nativeHarness{conn: &nativeConnector{info: nativeAppleInfo()}, tenantID: uuid.New()}
	if nativeApps == nil {
		nativeApps = map[string]string{testClientID: nativeAppID}
	}
	cfg := &socialLoginConfig{
		ClientID: "dev.ggid.auth.apple", AccountLinkingPrompt: prompt, NativeApps: nativeApps,
	}
	f.h = &Handler{
		socialConfigLoader:     func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) { return cfg, nil },
		socialConnectorFactory: func(string, *socialLoginConfig) (social.Connector, error) { return f.conn, nil },
		socialTicketIssuer: func(_ context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error) {
			f.ticketCalls++
			f.ticketUser, f.ticketTenant, f.ticketScopes = userID, tenantID, scopes
			return nativeTicket, nil
		},
		socialUserCreator: func(_ context.Context, _ uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
			f.created = info
			return uuid.New(), nil
		},
	}
	if provision != nil {
		f.h.socialUserProvisioner = func(_ context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
			f.provisioned = info
			return provision(tenantID)
		}
	}
	return f
}

func nativeBody() map[string]any {
	return map[string]any{
		"code":                  "native-apple-code",
		"user":                  map[string]string{"first_name": "Ada", "last_name": "Lovelace", "email": "spoofed@example.com"},
		"client_id":             testClientID,
		"redirect_uri":          testAppRedirect,
		"code_challenge":        testPKCEChallenge,
		"code_challenge_method": "S256",
		"scope":                 "openid profile offline_access",
		"state":                 "app-state-1",
		"nonce":                 "nonce-1",
	}
}

// post drives the handler the way the mux does: one prefix route serves the
// start, the callback and the native sign-in.
func (f *nativeHarness) post(t *testing.T, mutate func(map[string]any)) *httptest.ResponseRecorder {
	t.Helper()
	body := nativeBody()
	if mutate != nil {
		mutate(body)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	return w
}

type nativeAnswer struct {
	Redirect      string `json:"redirect"`
	AccountChoice *struct {
		State     string `json:"state"`
		Provider  string `json:"provider"`
		Email     string `json:"email"`
		Name      string `json:"name"`
		ExpiresIn int    `json:"expires_in"`
	} `json:"account_choice"`
	Error     string `json:"error"`
	ErrorCode string `json:"error_code"`
}

func decodeNative(t *testing.T, w *httptest.ResponseRecorder) nativeAnswer {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json (%s)", ct, w.Body.String())
	}
	var a nativeAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatalf("answer is not JSON: %v (%s)", err, w.Body.String())
	}
	return a
}

// A known account is answered the URL the app takes its code from: the
// authorize endpoint with the ticket, for the client, redirect URI, PKCE
// challenge, nonce and state the app sent. The connector is given the code
// and the App ID registered for the client - and the user object as the app
// sent it; what to make of its email is the connector's decision.
func TestSocialNative_KnownAccountAnswersTheAuthorizeURL(t *testing.T) {
	userID := uuid.New()
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return userID, nil })

	w := f.post(t, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	a := decodeNative(t, w)
	if a.AccountChoice != nil {
		t.Fatalf("a known account must not be offered a choice: %s", w.Body.String())
	}
	u, err := url.Parse(a.Redirect)
	if err != nil || u.Path != "/oauth/authorize" {
		t.Fatalf("redirect = %q, want /oauth/authorize?...", a.Redirect)
	}
	q := u.Query()
	if q.Get("client_id") != testClientID || q.Get("redirect_uri") != testAppRedirect ||
		q.Get("code_challenge") != testPKCEChallenge || q.Get("code_challenge_method") != "S256" ||
		q.Get("state") != "app-state-1" || q.Get("nonce") != "nonce-1" || q.Get("auth_ticket") != nativeTicket {
		t.Errorf("authorize parameters = %v", q)
	}
	if f.ticketCalls != 1 || f.ticketUser != userID || f.ticketTenant != f.tenantID {
		t.Errorf("ticket calls = %d for %s / %s, want 1 for the provisioned user of the tenant",
			f.ticketCalls, f.ticketUser, f.ticketTenant)
	}
	if strings.Join(f.ticketScopes, " ") != "openid profile offline_access" {
		t.Errorf("ticket scopes = %v", f.ticketScopes)
	}
	if f.conn.calls != 1 || f.conn.code != "native-apple-code" || f.conn.appID != nativeAppID {
		t.Errorf("connector was called %d times with code %q for app %q", f.conn.calls, f.conn.code, f.conn.appID)
	}
	if !strings.Contains(f.conn.userJSON, `"Lovelace"`) || !strings.Contains(f.conn.userJSON, "spoofed@example.com") {
		t.Errorf("the connector decides what the user object is worth; it got %q", f.conn.userJSON)
	}
	if f.provisioned == nil || f.provisioned.ExternalID != nativeAppleSub {
		t.Errorf("provisioned %+v, want the identity the connector verified", f.provisioned)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// An identity that belongs to no user is offered as a choice, in JSON. The
// choice continues through the ordinary provision endpoint and ends in the
// same authorize URL.
func TestSocialNative_ChoiceIsAnsweredAsJSONAndContinuesThroughProvision(t *testing.T) {
	f := newNativeHarness(nil, true, nil)

	w := f.post(t, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	a := decodeNative(t, w)
	choice := a.AccountChoice
	if choice == nil || a.Redirect != "" {
		t.Fatalf("answer = %s, want an account_choice", w.Body.String())
	}
	if _, err := uuid.Parse(choice.State); err != nil {
		t.Errorf("choice state = %q, want a state the provision endpoint accepts", choice.State)
	}
	if choice.Provider != "apple" || choice.Email != "ada@privaterelay.appleid.com" ||
		choice.Name != "Ada Lovelace" || choice.ExpiresIn != 600 {
		t.Errorf("account_choice = %+v", choice)
	}
	if f.ticketCalls != 0 {
		t.Errorf("no ticket before the choice, got %d", f.ticketCalls)
	}

	pw := linkingProvision(f.h, map[string]string{"state": choice.State, "action": "create"})
	redirect := linkingRedirect(t, pw)
	if !strings.Contains(redirect, "auth_ticket="+nativeTicket) {
		t.Errorf("provision redirect = %q", redirect)
	}
	if f.created == nil || f.created.ExternalID != nativeAppleSub || f.created.Name != "Ada Lovelace" {
		t.Errorf("created account for %+v, want the parked identity with its name", f.created)
	}
	if f.ticketCalls != 1 {
		t.Errorf("ticket calls = %d, want 1 after the choice", f.ticketCalls)
	}

	// The choice is single use.
	again := linkingProvision(f.h, map[string]string{"state": choice.State, "action": "create"})
	if a := decodeNative(t, again); again.Code != http.StatusBadRequest || a.ErrorCode != "invalid_state" {
		t.Errorf("a used choice answered %d %s, want 400 invalid_state", again.Code, again.Body.String())
	}
}

// Only a client the connector lists for native sign-in gets its code
// exchanged: the request cannot name the Apple client.
func TestSocialNative_ClientMustBeRegisteredForNativeSignIn(t *testing.T) {
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return uuid.New(), nil })

	w := f.post(t, func(b map[string]any) {
		b["client_id"] = "gcid_some_other_app"
		b["app_id"] = nativeAppID // not part of the contract; must not help
	})
	a := decodeNative(t, w)
	if w.Code != http.StatusForbidden || a.ErrorCode != "native_not_enabled" {
		t.Fatalf("status %d code %q, want 403 native_not_enabled (%s)", w.Code, a.ErrorCode, w.Body.String())
	}
	if f.conn.calls != 0 || f.ticketCalls != 0 {
		t.Errorf("connector calls = %d, ticket calls = %d, want none", f.conn.calls, f.ticketCalls)
	}

	// The same for a connector without any native app: native sign-in is
	// simply not offered, the web flow is.
	f = newNativeHarness(map[string]string{}, false, func(uuid.UUID) (uuid.UUID, error) { return uuid.New(), nil })
	w = f.post(t, nil)
	if a := decodeNative(t, w); w.Code != http.StatusForbidden || a.ErrorCode != "native_not_enabled" {
		t.Fatalf("status %d code %q, want 403 native_not_enabled (%s)", w.Code, a.ErrorCode, w.Body.String())
	}
}

func TestSocialNative_RejectsMalformedRequests(t *testing.T) {
	userID := uuid.New()
	cases := map[string]struct {
		mutate func(map[string]any)
		want   string
	}{
		"no client id":         {func(b map[string]any) { delete(b, "client_id") }, "client_id is required"},
		"no code":              {func(b map[string]any) { delete(b, "code") }, "code is required"},
		"blank code":           {func(b map[string]any) { b["code"] = "  " }, "code is required"},
		"no code challenge":    {func(b map[string]any) { delete(b, "code_challenge") }, "code_challenge is required"},
		"short code challenge": {func(b map[string]any) { b["code_challenge"] = "too-short" }, "invalid code_challenge"},
		"plain challenge":      {func(b map[string]any) { b["code_challenge_method"] = "plain" }, "must be S256"},
		"no redirect uri":      {func(b map[string]any) { delete(b, "redirect_uri") }, "redirect_uri is required"},
		"relative redirect":    {func(b map[string]any) { b["redirect_uri"] = "/callback" }, "invalid redirect_uri"},
		"redirect fragment":    {func(b map[string]any) { b["redirect_uri"] = testAppRedirect + "#x" }, "invalid redirect_uri"},
		"long state":           {func(b map[string]any) { b["state"] = strings.Repeat("s", 513) }, "state parameter too long"},
	}
	for name, c := range cases {
		f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return userID, nil })
		w := f.post(t, c.mutate)
		a := decodeNative(t, w)
		if w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_request" || !strings.Contains(a.Error, c.want) {
			t.Errorf("%s: status %d code %q error %q, want 400 invalid_request mentioning %q",
				name, w.Code, a.ErrorCode, a.Error, c.want)
		}
		if f.conn.calls != 0 {
			t.Errorf("%s: the code was exchanged for a request that is not valid", name)
		}
	}

	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return userID, nil })

	// Not JSON, not a POST, and no tenant.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native", strings.NewReader("{not json"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	if a := decodeNative(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_request" {
		t.Errorf("a body that is not JSON answered %d %s", w.Code, w.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/v1/auth/social/apple/native", nil)
	get.Header.Set("X-Tenant-ID", f.tenantID.String())
	w = httptest.NewRecorder()
	f.h.handleSocialLogin(w, get)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Errorf("GET answered %d with Allow %q, want 405 and Allow: POST", w.Code, w.Header().Get("Allow"))
	}

	body, _ := json.Marshal(nativeBody())
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	if a := decodeNative(t, w); w.Code != http.StatusBadRequest || !strings.Contains(a.Error, "tenant context required") {
		t.Errorf("a request without a tenant answered %d %s, want 400 naming the tenant", w.Code, w.Body.String())
	}

	// A body over the limit is cut off, which is a decode error.
	oversized, _ := json.Marshal(map[string]any{"code": strings.Repeat("c", socialNativeBodyLimit+1)})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/social/apple/native", bytes.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w = httptest.NewRecorder()
	f.h.handleSocialLogin(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("an oversized body answered %d, want 400", w.Code)
	}
	if f.conn.calls != 0 {
		t.Errorf("connector calls = %d, want none", f.conn.calls)
	}
}

// A code Apple refused is the app's to fix by showing the sheet again; any
// other failure of the exchange is this side's and must not read as one.
func TestSocialNative_ExchangeFailures(t *testing.T) {
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return uuid.New(), nil })

	f.conn.err = fmt.Errorf("%w (invalid_grant)", social.ErrCodeRejected)
	w := f.post(t, nil)
	if a := decodeNative(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_code" {
		t.Fatalf("a rejected code answered %d %s, want 400 invalid_code", w.Code, w.Body.String())
	}

	f.conn.err = errors.New("apple token exchange: Post \"https://appleid.apple.com/auth/token\": dial tcp: i/o timeout")
	w = f.post(t, nil)
	if a := decodeNative(t, w); w.Code != http.StatusBadGateway || a.ErrorCode != "upstream_error" {
		t.Fatalf("an unreachable provider answered %d %s, want 502 upstream_error", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "dial tcp") {
		t.Errorf("the answer carries the internal error: %s", w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Errorf("ticket calls = %d, want none for a failed exchange", f.ticketCalls)
	}
}

// A connector that has no native sign-in (any provider but Apple today)
// says so instead of being driven with a code it cannot exchange.
func TestSocialNative_ConnectorWithoutNativeSignIn(t *testing.T) {
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) { return uuid.New(), nil })
	f.h.socialConnectorFactory = func(string, *socialLoginConfig) (social.Connector, error) {
		return &fakeSocialConnector{}, nil
	}

	w := f.post(t, nil)
	if a := decodeNative(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_request" ||
		!strings.Contains(a.Error, "no native sign-in") {
		t.Fatalf("status %d code %q error %q, want 400 invalid_request naming the missing native sign-in",
			w.Code, a.ErrorCode, a.Error)
	}
}

// With the prompt off, the one case that still stops at the choice is an
// address that belongs to an account which has not verified it. That is
// true for a native sign-in as well.
func TestSocialNative_UnverifiedAddressStopsAtTheChoiceWithThePromptOff(t *testing.T) {
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, service.ErrIdentityConflict
	})

	w := f.post(t, nil)
	a := decodeNative(t, w)
	if w.Code != http.StatusOK || a.AccountChoice == nil {
		t.Fatalf("status %d answer %s, want 200 with an account_choice", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Errorf("ticket calls = %d, want none before the choice", f.ticketCalls)
	}
}

func TestSocialNative_ProvisioningFailureIsAnError(t *testing.T) {
	f := newNativeHarness(nil, false, func(uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, errors.New("identity is down")
	})

	w := f.post(t, nil)
	if a := decodeNative(t, w); w.Code != http.StatusInternalServerError || a.ErrorCode != "server_error" {
		t.Fatalf("status %d code %q, want 500 server_error (%s)", w.Code, a.ErrorCode, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "identity is down") {
		t.Errorf("the answer carries the internal error: %s", w.Body.String())
	}
}
