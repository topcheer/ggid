package social

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
)

// The proof of an account deletion keeps the refresh token of its exchange for
// one thing: taking the person's authorization back. These tests stand where
// Apple stands for both - the mock's token endpoint, which issues the refresh
// token, and its revoke endpoint.

const (
	appleTestAppID  = "gg.ai.mingli"
	appleTestTeamID = "EGZFS7M525"
	appleTestKeyID  = "D57NDZXMMB"
)

func appleTeamKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the team's key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal the team's key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// appleConnectorWithTheTeamKey is the connector of a tenant that configured
// the team's .p8 key, pointed at the mock.
func appleConnectorWithTheTeamKey(t *testing.T, m *appleMock) *appleConnector {
	t.Helper()
	conn, err := NewAppleConnectorWithKey("dev.ggid.auth.apple", appleTestTeamID, appleTestKeyID, appleTeamKey(t))
	if err != nil {
		t.Fatalf("NewAppleConnectorWithKey: %v", err)
	}
	ac, ok := conn.(*appleConnector)
	if !ok {
		t.Fatalf("NewAppleConnectorWithKey answered a %T, want *appleConnector", conn)
	}
	ac.config.Endpoint = m.endpoint()
	return ac
}

// appleConnectorPreSigned is the connector of a tenant that configured a
// pre-signed client secret for its Services ID, pointed at the mock.
func appleConnectorPreSigned(t *testing.T, m *appleMock) *appleConnector {
	t.Helper()
	ac, ok := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	if !ok {
		t.Fatalf("NewAppleConnector answered a %T, want *appleConnector", ac)
	}
	ac.config.Endpoint = m.endpoint()
	return ac
}

func TestAppleNativeCode_HandsOutTheRefreshTokenOfTheExchange(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, with(appleClaims(), "aud", appleTestAppID))
	m.refreshToken = "rt-issued-for-the-app"
	ac := appleConnectorWithTheTeamKey(t, m)

	info, tokens, err := ac.HandleNativeCodeWithTokens(mockCtx(m.ts.URL), "native-code-1", appleTestAppID, "")
	if err != nil {
		t.Fatalf("HandleNativeCodeWithTokens: %v", err)
	}
	if tokens == nil || tokens.RefreshToken != "rt-issued-for-the-app" {
		t.Errorf("tokens = %+v, want the refresh token Apple issued for the app", tokens)
	}
	if info == nil || info.ExternalID != "apple-abc" || info.Provider != "apple" {
		t.Errorf("identity = %+v", info)
	}

	// The sign-in path answers with the identity alone, as it always did.
	m.refreshToken = "rt-not-handed-out"
	info, err = ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-2", appleTestAppID, "")
	if err != nil {
		t.Fatalf("HandleNativeCode: %v", err)
	}
	if info == nil || info.ExternalID != "apple-abc" {
		t.Errorf("identity = %+v", info)
	}

	// When Apple issues no refresh token, nil is handed out, not an empty one.
	m.refreshToken = ""
	_, tokens, err = ac.HandleNativeCodeWithTokens(mockCtx(m.ts.URL), "native-code-3", appleTestAppID, "")
	if err != nil {
		t.Fatalf("HandleNativeCodeWithTokens: %v", err)
	}
	if tokens != nil {
		t.Errorf("tokens = %+v, want nil: Apple issued no refresh token", tokens)
	}
}

// The web flows are untouched by the refresh token: it is not handed out, and
// not missed.
func TestAppleWebFlows_IgnoreTheRefreshToken(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, appleClaims())
	m.refreshToken = "rt-of-a-web-sign-in"
	ac := appleConnectorWithTheTeamKey(t, m)

	form := url.Values{"code": {"auth-code-1"}, "state": {"state-1"}}
	info, err := ac.HandleFormCallback(mockCtx(m.ts.URL), form, m.ts.URL+"/callback")
	if err != nil {
		t.Fatalf("HandleFormCallback: %v", err)
	}
	if info == nil || info.ExternalID != "apple-abc" {
		t.Errorf("identity = %+v", info)
	}
}

func TestTokens_AreNeverSerialized(t *testing.T) {
	out, err := json.Marshal(Tokens{RefreshToken: "a-credential"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(out) != "{}" {
		t.Errorf("json.Marshal(Tokens) = %s, want {}: a refresh token is a credential", out)
	}
}

func TestAppleRevoke_SendsWhatAppleNeedsForTheTokensClient(t *testing.T) {
	m := newAppleMock(t)
	ac := appleConnectorWithTheTeamKey(t, m)

	if err := ac.RevokeRefreshToken(mockCtx(m.ts.URL), "rt-1", appleTestAppID); err != nil {
		t.Fatalf("RevokeRefreshToken: %v", err)
	}
	if m.revokeCalls != 1 {
		t.Fatalf("Apple was asked %d times, want once", m.revokeCalls)
	}
	form := m.revokeForm
	if form.Get("client_id") != appleTestAppID || form.Get("token") != "rt-1" || form.Get("token_type_hint") != "refresh_token" {
		t.Errorf("revoke form = %v", form)
	}
	// The client secret is signed, freshly, for the client the token was
	// issued to: a token of one app cannot be revoked as another.
	unparsed, _, err := jwt.NewParser().ParseUnverified(form.Get("client_secret"), jwt.MapClaims{})
	if err != nil {
		t.Fatalf("the client secret is not a JWT: %v", err)
	}
	claims, ok := unparsed.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatalf("the client secret's claims are a %T, want jwt.MapClaims", unparsed.Claims)
	}
	if claims["sub"] != appleTestAppID {
		t.Errorf("client secret sub = %v, want the App ID %q", claims["sub"], appleTestAppID)
	}
	if claims["iss"] != appleTestTeamID || claims["aud"] != appleIssuer {
		t.Errorf("client secret iss/aud = %v/%v, want the team %q and Apple %q", claims["iss"], claims["aud"], appleTestTeamID, appleIssuer)
	}
}

func TestAppleRevoke_APreSignedSecretIsBoundToItsClient(t *testing.T) {
	m := newAppleMock(t)
	ac := appleConnectorPreSigned(t, m)

	if err := ac.RevokeRefreshToken(mockCtx(m.ts.URL), "rt-1", "dev.ggid.auth.apple"); err != nil {
		t.Fatalf("RevokeRefreshToken for the secret's own client: %v", err)
	}
	if m.revokeCalls != 1 || m.revokeForm.Get("client_secret") != "pre-signed-secret" {
		t.Errorf("calls = %d, form = %v", m.revokeCalls, m.revokeForm)
	}
	// For another client the secret would be refused by Apple anyway: it is
	// not sent.
	if err := ac.RevokeRefreshToken(mockCtx(m.ts.URL), "rt-1", appleTestAppID); err == nil {
		t.Fatal("revoking for another client with a pre-signed secret answered nil, want an error")
	}
	if m.revokeCalls != 1 {
		t.Errorf("Apple was asked %d times, want once: the bound secret must not be sent for another client", m.revokeCalls)
	}
}

func TestAppleRevoke_WhatApplesAnswersMean(t *testing.T) {
	cases := map[string]struct {
		status   int    // 0: Apple answers 200
		answer   string // its error code
		wantErr  bool   // an error worth another try
		rejected bool   // ErrRevokeRejected: not worth another try
	}{
		"taken back":                    {status: 0},
		"nothing left behind the token": {status: 400, answer: "invalid_grant"},
		"the client is not recognised":  {status: 400, answer: "invalid_client", wantErr: true, rejected: true},
		"the request is malformed":      {status: 400, answer: "invalid_request", wantErr: true, rejected: true},
		"an answer that is not a code":  {status: 400, answer: "<script>alert(1)</script> rt-credential", wantErr: true, rejected: true},
		"Apple fails":                   {status: 500, answer: "internal_error", wantErr: true},
		"Apple is down for a while":     {status: 503, wantErr: true},
	}
	for name, c := range cases {
		m := newAppleMock(t)
		ac := appleConnectorWithTheTeamKey(t, m)
		m.revokeStatus, m.revokeAnswer = c.status, c.answer

		err := ac.RevokeRefreshToken(mockCtx(m.ts.URL), "rt-credential", appleTestAppID)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %t", name, err, c.wantErr)
			continue
		}
		if errors.Is(err, ErrRevokeRejected) != c.rejected {
			t.Errorf("%s: ErrRevokeRejected = %t, want %t (%v)", name, errors.Is(err, ErrRevokeRejected), c.rejected, err)
		}
		if m.revokeCalls != 1 {
			t.Errorf("%s: Apple was asked %d times, want once", name, m.revokeCalls)
		}
		if err != nil && (strings.Contains(err.Error(), "rt-credential") || strings.Contains(err.Error(), "<script>")) {
			t.Errorf("%s: the error carries what was sent or what Apple said: %v", name, err)
		}
	}
}

func TestAppleRevoke_WithoutATokenAsksNothing(t *testing.T) {
	m := newAppleMock(t)
	ac := appleConnectorWithTheTeamKey(t, m)

	if err := ac.RevokeRefreshToken(mockCtx(m.ts.URL), "", appleTestAppID); err == nil {
		t.Fatal("revoking without a refresh token answered nil, want an error")
	}
	if m.revokeCalls != 0 {
		t.Errorf("Apple was asked %d times, want none", m.revokeCalls)
	}
}

func TestAppleRevoke_AppleNotAnsweringIsAnErrorWorthAnotherTry(t *testing.T) {
	// No mock: a server that is not there any more. The request context is a
	// plain one, as in production, so Go's default client is used and the
	// transport fails.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	conn, err := NewAppleConnectorWithKey("dev.ggid.auth.apple", appleTestTeamID, appleTestKeyID, appleTeamKey(t))
	if err != nil {
		t.Fatalf("NewAppleConnectorWithKey: %v", err)
	}
	ac, ok := conn.(*appleConnector)
	if !ok {
		t.Fatalf("NewAppleConnectorWithKey answered a %T, want *appleConnector", conn)
	}
	ac.config.Endpoint = oauth2.Endpoint{AuthURL: gone.URL + "/auth", TokenURL: gone.URL + "/token"}

	err = ac.RevokeRefreshToken(context.Background(), "rt-1", appleTestAppID)
	if err == nil {
		t.Fatal("Apple not answering gave no error")
	}
	if errors.Is(err, ErrRevokeRejected) {
		t.Errorf("not answering was taken for a refusal: %v", err)
	}
	if strings.Contains(err.Error(), "rt-1") {
		t.Errorf("the error carries the token: %v", err)
	}
}

func TestAppleRevokeURL_FollowsTheTokenEndpoint(t *testing.T) {
	cases := map[string]string{
		"https://appleid.apple.com/auth/token":    "https://appleid.apple.com/auth/revoke",
		"https://appleid.apple.com.cn/auth/token": "https://appleid.apple.com.cn/auth/revoke",
		"http://127.0.0.1:1234/token":             "http://127.0.0.1:1234/revoke",
	}
	for token, want := range cases {
		if got := appleRevokeURL(token); got != want {
			t.Errorf("appleRevokeURL(%q) = %q, want %q", token, got, want)
		}
	}
}
