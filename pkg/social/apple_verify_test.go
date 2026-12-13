package social

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
)

// The tests in this file stand up a local stand-in for Apple: a keys endpoint
// and a token endpoint. The connector under test is pointed at it through the
// package-level appleJWKSURL and the connector's oauth2 endpoint.

const appleTestKID = "apple-test-key"

// appleMock is a local stand-in for Apple's token and keys endpoints.
type appleMock struct {
	ts      *httptest.Server
	key     *rsa.PrivateKey // the key it publishes
	idToken string          // what its token endpoint returns
	form    url.Values      // the form of the last token exchange
	// rejectWith, when set, makes the token endpoint refuse the code with
	// this OAuth error instead of answering a token.
	rejectWith string

	// refreshToken, when set, is the refresh token the token endpoint issues.
	refreshToken string
	// revokeForm is the form of the last call to the revoke endpoint and
	// revokeCalls how many were made; revokeStatus and revokeAnswer are what
	// it answers instead of 200 (revokeStatus 0).
	revokeForm   url.Values
	revokeCalls  int
	revokeStatus int
	revokeAnswer string
}

func appleTestKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return key
}

func appleSign(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims(claims))
	token.Header["kid"] = kid
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatalf("sign id_token: %v", err)
	}
	return signed
}

func appleJWKSDoc(t *testing.T, key *rsa.PrivateKey, kid string) []byte {
	t.Helper()
	doc := map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
	}}}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal JWKS: %v", err)
	}
	return out
}

func newAppleMock(t *testing.T) *appleMock {
	t.Helper()
	m := &appleMock{key: appleTestKey(t)}
	m.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			_ = r.ParseForm()
			m.form = r.PostForm
			w.Header().Set("Content-Type", "application/json")
			if m.rejectWith != "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": m.rejectWith})
				return
			}
			issued := map[string]any{
				"access_token": "mock-at", "token_type": "Bearer", "expires_in": 3600, "id_token": m.idToken,
			}
			if m.refreshToken != "" {
				issued["refresh_token"] = m.refreshToken
			}
			_ = json.NewEncoder(w).Encode(issued)
		case r.Method == http.MethodPost && r.URL.Path == "/revoke":
			_ = r.ParseForm()
			m.revokeForm = r.PostForm
			m.revokeCalls++
			w.Header().Set("Content-Type", "application/json")
			if m.revokeStatus != 0 {
				w.WriteHeader(m.revokeStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": m.revokeAnswer})
				return
			}
			_, _ = w.Write([]byte("{}"))
		case r.Method == http.MethodGet && r.URL.Path == "/auth/keys":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(appleJWKSDoc(t, m.key, appleTestKID))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.ts.Close)
	oldURL := appleJWKSURL
	appleJWKSURL = m.ts.URL + "/auth/keys"
	appleKeys = appleKeyCache{} // nothing an earlier test cached applies here
	t.Cleanup(func() { appleJWKSURL = oldURL; appleKeys = appleKeyCache{} })
	return m
}

// signIDToken makes the mock's token endpoint return these claims, signed
// with the key the mock publishes.
func (m *appleMock) signIDToken(t *testing.T, claims map[string]any) {
	t.Helper()
	claims = with(claims, "iat", time.Now().Add(-time.Minute).Unix())
	if _, ok := claims["exp"]; !ok {
		claims["exp"] = time.Now().Add(time.Hour).Unix()
	}
	m.idToken = appleSign(t, m.key, appleTestKID, claims)
}

func (m *appleMock) endpoint() oauth2.Endpoint {
	return oauth2.Endpoint{AuthURL: m.ts.URL + "/auth", TokenURL: m.ts.URL + "/token"}
}

func with(base map[string]any, k string, v any) map[string]any {
	out := map[string]any{}
	for key, val := range base {
		out[key] = val
	}
	out[k] = v
	return out
}

func appleClaims() map[string]any {
	return map[string]any{
		"iss": appleIssuer, "aud": "dev.ggid.auth.apple", "sub": "apple-abc",
		"email": "someone@privaterelay.appleid.com", "email_verified": "true",
	}
}

// --- the form_post callback ---

func TestAppleFormCallback_ReadsThePostedForm(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, appleClaims())
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	ac.config.Endpoint = m.endpoint()

	form := url.Values{
		"code":  {"auth-code-1"},
		"state": {"state-1"},
		"user":  {`{"name":{"firstName":"Ada","lastName":"Lovelace"},"email":"someone@privaterelay.appleid.com"}`},
	}
	info, err := ac.HandleFormCallback(mockCtx(m.ts.URL), form, m.ts.URL+"/callback")
	if err != nil {
		t.Fatalf("HandleFormCallback: %v", err)
	}
	if info.ExternalID != "apple-abc" || info.Email != "someone@privaterelay.appleid.com" || info.Provider != "apple" {
		t.Errorf("identity = %+v", info)
	}
	if info.Name != "Ada Lovelace" {
		t.Errorf("Name = %q, want the name Apple sends in the form on the first authorization", info.Name)
	}
	if !info.EmailVerified {
		t.Error("EmailVerified = false, want true")
	}
	sent := m.form
	if sent.Get("code") != "auth-code-1" || sent.Get("client_id") != "dev.ggid.auth.apple" ||
		sent.Get("client_secret") != "pre-signed-secret" || sent.Get("redirect_uri") != m.ts.URL+"/callback" {
		t.Errorf("token exchange form = %v", sent)
	}
}

// On later authorizations Apple sends no `user` field; the identity then comes
// from the ID token alone.
func TestAppleFormCallback_WithoutTheUserField(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, with(appleClaims(), "email", "someone@icloud.com"))
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	ac.config.Endpoint = m.endpoint()

	info, err := ac.HandleFormCallback(mockCtx(m.ts.URL), url.Values{"code": {"c2"}, "state": {"s2"}}, m.ts.URL+"/callback")
	if err != nil {
		t.Fatalf("HandleFormCallback: %v", err)
	}
	if info.Name != "" || info.Email != "someone@icloud.com" {
		t.Errorf("identity = %+v", info)
	}
}

// The ID token carries no email on some authorizations; the form's value is
// used then.
func TestAppleFormCallback_EmailFromTheFormWhenTheTokenHasNone(t *testing.T) {
	m := newAppleMock(t)
	claims := appleClaims()
	delete(claims, "email")
	m.signIDToken(t, claims)
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	ac.config.Endpoint = m.endpoint()

	info, err := ac.HandleFormCallback(mockCtx(m.ts.URL), url.Values{
		"code": {"c3"}, "user": {`{"name":{"firstName":"Ada","lastName":"Lovelace"},"email":"ada@icloud.com"}`},
	}, m.ts.URL+"/callback")
	if err != nil {
		t.Fatalf("HandleFormCallback: %v", err)
	}
	if info.Email != "ada@icloud.com" {
		t.Errorf("Email = %q", info.Email)
	}
}

func TestAppleFormCallback_MissingCode(t *testing.T) {
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	if _, err := ac.HandleFormCallback(context.Background(), url.Values{"state": {"s"}}, "https://x/cb"); err == nil {
		t.Fatal("expected an error for a form without a code")
	}
	if _, err := ac.HandleFormCallback(context.Background(), nil, "https://x/cb"); err == nil {
		t.Fatal("expected an error for a nil form")
	}
}

// The authorization request must ask Apple to post the result, because that is
// the only callback this connector can consume.
func TestAppleGetAuthURL_RequestsFormPost(t *testing.T) {
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret")
	raw, err := ac.GetAuthURL(context.Background(), "state-1", "https://auth.example/api/v1/auth/social/apple/callback")
	if err != nil {
		t.Fatalf("GetAuthURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("GetAuthURL returned %q: %v", raw, err)
	}
	q := u.Query()
	if u.Host != "appleid.apple.com" || q.Get("response_mode") != "form_post" || q.Get("response_type") != "code" ||
		q.Get("client_id") != "dev.ggid.auth.apple" || q.Get("redirect_uri") != "https://auth.example/api/v1/auth/social/apple/callback" {
		t.Errorf("authorization URL = %s", raw)
	}
	if q.Get("scope") == "" || !containsField(q.Get("scope"), "name") || !containsField(q.Get("scope"), "email") {
		t.Errorf("scope = %q, want name and email", q.Get("scope"))
	}
}

func containsField(list, field string) bool {
	start := 0
	for i := 0; i <= len(list); i++ {
		if i == len(list) || list[i] == ' ' {
			if list[start:i] == field {
				return true
			}
			start = i + 1
		}
	}
	return false
}

// --- ID token verification ---

func TestVerifyAppleIDToken_Rejections(t *testing.T) {
	m := newAppleMock(t)
	valid := appleClaims()
	m.signIDToken(t, valid)

	cases := map[string]string{
		"valid":                           m.idToken,
		"wrong audience":                  appleSign(t, m.key, appleTestKID, with(valid, "aud", "another.client")),
		"wrong issuer":                    appleSign(t, m.key, appleTestKID, with(valid, "iss", "https://evil.example")),
		"expired":                         appleSign(t, m.key, appleTestKID, with(valid, "exp", time.Now().Add(-2*time.Hour).Unix())),
		"no sub":                          appleSign(t, m.key, appleTestKID, with(valid, "sub", "")),
		"not signed by the published key": appleSign(t, appleTestKey(t), appleTestKID, valid),
		"no kid":                          signWithoutKID(t, m.key, valid),
	}
	for name, tok := range cases {
		_, err := verifyAppleIDToken(context.Background(), tok, "dev.ggid.auth.apple")
		if name == "valid" {
			if err != nil {
				t.Fatalf("valid token rejected: %v", err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted a token that should have been rejected", name)
		}
	}
	if _, err := verifyAppleIDToken(context.Background(), m.idToken, ""); err == nil {
		t.Error("accepted a token when no audience was required")
	}
}

func signWithoutKID(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims(claims))
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signed
}

// A forged token reaches the connector only through the token endpoint's
// response, but it must still not authenticate anyone.
func TestAppleHandleCallback_ForgedIDToken(t *testing.T) {
	m := newAppleMock(t)
	m.idToken = appleSign(t, appleTestKey(t), appleTestKID, appleClaims()) // signed by a key the mock does not publish
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	ac.config.Endpoint = m.endpoint()

	info, err := ac.HandleCallback(mockCtx(m.ts.URL), "code", "state", m.ts.URL+"/callback")
	if err == nil {
		t.Fatalf("a token signed by an unknown key was accepted: %+v", info)
	}
}

// `alg: none` and symmetric signing must never pass, whatever the header says.
func TestVerifyAppleIDToken_AlgNoneAndHMAC(t *testing.T) {
	newAppleMock(t) // only to point the verifier at a reachable keys endpoint
	claims := with(appleClaims(), "iat", time.Now().Add(-time.Minute).Unix())
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims(claims)).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("sign none: %v", err)
	}
	if _, err := verifyAppleIDToken(context.Background(), unsigned, "dev.ggid.auth.apple"); err == nil {
		t.Fatal("alg=none accepted")
	}
	hmac, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims(claims)).SignedString([]byte("secret"))
	if err != nil {
		t.Fatalf("sign hmac: %v", err)
	}
	if _, err := verifyAppleIDToken(context.Background(), hmac, "dev.ggid.auth.apple"); err == nil {
		t.Fatal("HS256 accepted")
	}
}

// Apple rotates its keys: a token carrying a kid the cache has not seen must
// trigger a refetch rather than a hard failure.
func TestAppleKeys_RefetchedForAnUnknownKid(t *testing.T) {
	// Apple publishes key A under kid A, then rotates to key B under kid B.
	keyA, keyB := appleTestKey(t), appleTestKey(t)
	type entry struct {
		key *rsa.PrivateKey
		kid string
	}
	published := entry{keyA, "apple-key-a"}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(appleJWKSDoc(t, published.key, published.kid))
	}))
	defer ts.Close()
	oldURL := appleJWKSURL
	appleJWKSURL = ts.URL
	appleKeys = appleKeyCache{}
	t.Cleanup(func() { appleJWKSURL = oldURL; appleKeys = appleKeyCache{} })

	claimsNow := func() map[string]any {
		c := appleClaims()
		c["iat"], c["exp"] = time.Now().Add(-time.Minute).Unix(), time.Now().Add(time.Hour).Unix()
		return c
	}
	tokenA := appleSign(t, keyA, "apple-key-a", claimsNow())
	prof, err := verifyAppleIDToken(context.Background(), tokenA, "dev.ggid.auth.apple")
	if err != nil {
		t.Fatalf("first token rejected: %v", err)
	}
	if prof.Sub != "apple-abc" || prof.raw["email_verified"] != "true" {
		t.Errorf("profile = %+v raw=%v", prof, prof.raw)
	}

	// Rotation: the cache is still fresh, so kid B is not in it and has to be
	// fetched - an unknown kid must not be a hard failure.
	published = entry{keyB, "apple-key-b"}
	tokenB := appleSign(t, keyB, "apple-key-b", claimsNow())
	if _, err := verifyAppleIDToken(context.Background(), tokenB, "dev.ggid.auth.apple"); err != nil {
		t.Fatalf("after rotation the token was rejected although the new key is published: %v", err)
	}
	// The retired kid is gone from Apple's document, so a token signed with
	// it is rejected from the refetch on: the published document is the only
	// authority on which keys are still valid.
	if _, err := verifyAppleIDToken(context.Background(), tokenA, "dev.ggid.auth.apple"); err == nil {
		t.Error("a token signed with a key Apple no longer publishes was accepted")
	}
}

func TestAppleConnector_ImplementsFormCallback(t *testing.T) {
	if _, ok := NewAppleConnector("id", "secret").(FormCallbackConnector); !ok {
		t.Fatal("the Apple connector does not implement FormCallbackConnector")
	}
}

// --- the native sign-in sheet's code ---

func newNativeAppleConnector(t *testing.T, m *appleMock) *appleConnector {
	t.Helper()
	pemKey, _ := appleTestP8(t)
	conn, err := NewAppleConnectorWithKey("dev.ggid.auth.apple", "EGZFS7M525", "D57NDZXMMB", pemKey)
	if err != nil {
		t.Fatalf("NewAppleConnectorWithKey: %v", err)
	}
	ac := conn.(*appleConnector)
	ac.config.Endpoint = m.endpoint()
	return ac
}

// The code the platform's sheet returned was issued for the app's App ID, so
// that - not the connector's Services ID - is the client of the exchange and
// the audience of the ID token. No redirect URI is sent.
func TestAppleNativeCode_ExchangesForTheAppID(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, with(with(appleClaims(), "aud", "gg.ai.mingli"), "sub", "native-abc"))
	ac := newNativeAppleConnector(t, m)

	info, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-1", "gg.ai.mingli",
		`{"first_name":"Ada","last_name":"Lovelace","email":"spoof@example.com"}`)
	if err != nil {
		t.Fatalf("HandleNativeCode: %v", err)
	}
	if info.Provider != "apple" || info.ExternalID != "native-abc" || !info.EmailVerified {
		t.Errorf("identity = %+v", info)
	}
	if info.Name != "Ada Lovelace" {
		t.Errorf("Name = %q, want the name of the first authorization", info.Name)
	}
	if info.Email != "someone@privaterelay.appleid.com" {
		t.Errorf("Email = %q, want the ID token's address", info.Email)
	}
	if sent := m.form; sent.Get("code") != "native-code-1" || sent.Get("client_id") != "gg.ai.mingli" ||
		sent.Has("redirect_uri") {
		t.Errorf("token exchange form = %v", sent)
	}
	unparsed, _, err := jwt.NewParser().ParseUnverified(m.form.Get("client_secret"), jwt.MapClaims{})
	if err != nil {
		t.Fatalf("the exchange did not carry a JWT client secret: %v", err)
	}
	claims, ok := unparsed.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatalf("client secret claims = %T", unparsed.Claims)
	}
	if unparsed.Header["kid"] != "D57NDZXMMB" || claims["sub"] != "gg.ai.mingli" || claims["iss"] != "EGZFS7M525" {
		t.Errorf("client secret = %v %v", unparsed.Header, claims)
	}
}

// The app sent the user object, so its address is worth nothing: an address
// comes from the ID token, which Apple signed. A fabricated one must not
// reach the account that is matched by address.
func TestAppleNativeCode_EmailOnlyFromTheIDToken(t *testing.T) {
	m := newAppleMock(t)
	claims := with(appleClaims(), "aud", "gg.ai.mingli")
	delete(claims, "email")
	delete(claims, "email_verified") // Apple sends the flag only with the address
	m.signIDToken(t, claims)
	ac := newNativeAppleConnector(t, m)

	info, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-2", "gg.ai.mingli",
		`{"first_name":"Mallory","email":"victim@example.com"}`)
	if err != nil {
		t.Fatalf("HandleNativeCode: %v", err)
	}
	if info.Email != "" {
		t.Fatalf("Email = %q, want none: the ID token has none and the app's value proves nothing", info.Email)
	}
	if info.EmailVerified || info.Name != "Mallory" {
		t.Errorf("identity = %+v", info)
	}

	// The shape of Apple's form_post `user` object is not this endpoint's:
	// sent here, it is not mistaken for a name.
	info, err = ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-2b", "gg.ai.mingli",
		`{"name":{"firstName":"Nobody","lastName":"Known"}}`)
	if err != nil {
		t.Fatalf("HandleNativeCode with the form's shape: %v", err)
	}
	if info.Name != "" {
		t.Errorf("Name = %q from the form_post shape, want none: the native sign-in sends first_name / last_name", info.Name)
	}
}

// An ID token addressed to another client - the Services ID of the web flow,
// or another app's App ID - does not identify the person signing in here.
func TestAppleNativeCode_TokenForAnotherClientIsRejected(t *testing.T) {
	m := newAppleMock(t)
	m.signIDToken(t, appleClaims()) // aud is the Services ID
	ac := newNativeAppleConnector(t, m)

	if _, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-3", "gg.ai.mingli", ""); err == nil {
		t.Fatal("expected the ID token of another client to be rejected")
	}
}

// A native exchange needs the .p8 key: a pre-signed client secret is bound
// to the Services ID it was made for.
func TestAppleNativeCode_NeedsTheKey(t *testing.T) {
	m := newAppleMock(t)
	ac := NewAppleConnector("dev.ggid.auth.apple", "pre-signed-secret").(*appleConnector)
	ac.config.Endpoint = m.endpoint()

	if _, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-4", "gg.ai.mingli", ""); err == nil {
		t.Fatal("expected an error: a pre-signed secret cannot sign for an App ID")
	}
	if m.form != nil {
		t.Errorf("the token endpoint was called with %v", m.form)
	}
	if _, err := ac.HandleNativeCode(context.Background(), "", "gg.ai.mingli", ""); err == nil {
		t.Fatal("expected an error for a missing code")
	}
	if _, err := ac.HandleNativeCode(context.Background(), "c", "", ""); err == nil {
		t.Fatal("expected an error for a missing app id")
	}
}

// A code Apple refuses is reported as ErrCodeRejected, apart from every
// other failure of the exchange.
func TestAppleNativeCode_AppleRejectsTheCode(t *testing.T) {
	m := newAppleMock(t)
	m.rejectWith = "invalid_grant"
	ac := newNativeAppleConnector(t, m)

	_, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "used-already", "gg.ai.mingli", "")
	if !errors.Is(err, ErrCodeRejected) {
		t.Fatalf("err = %v, want ErrCodeRejected", err)
	}

	// Anything else is not the code's fault and must not read as if it were.
	m.rejectWith = "invalid_client"
	if _, err := ac.HandleNativeCode(mockCtx(m.ts.URL), "native-code-6", "gg.ai.mingli", ""); errors.Is(err, ErrCodeRejected) {
		t.Fatalf("err = %v, an invalid client is a configuration problem, not a rejected code", err)
	}
}

func TestAppleConnector_ImplementsNativeCode(t *testing.T) {
	if _, ok := NewAppleConnector("id", "secret").(NativeCodeConnector); !ok {
		t.Fatal("the Apple connector does not implement NativeCodeConnector")
	}
}

// --- client secret generated from the .p8 key ---

func appleTestP8(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), key
}

func TestAppleClientSecretFromKey(t *testing.T) {
	pemKey, priv := appleTestP8(t)
	conn, err := NewAppleConnectorWithKey("dev.ggid.auth.apple", "EGZFS7M525", "D57NDZXMMB", pemKey)
	if err != nil {
		t.Fatalf("NewAppleConnectorWithKey: %v", err)
	}
	ac := conn.(*appleConnector)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ac.now = func() time.Time { return now }

	secret, err := ac.clientSecretNow()
	if err != nil {
		t.Fatalf("clientSecretNow: %v", err)
	}
	token, err := jwt.Parse(secret, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodECDSA); !ok {
			return nil, errors.New("not ECDSA")
		}
		return &priv.PublicKey, nil
	}, jwt.WithValidMethods([]string{"ES256"}), jwt.WithoutClaimsValidation()) // lifetime asserted below against the injected clock
	if err != nil {
		t.Fatalf("the generated client secret does not parse as an ES256 JWT: %v", err)
	}
	if token.Header["kid"] != "D57NDZXMMB" {
		t.Errorf("kid = %v", token.Header["kid"])
	}
	claims := token.Claims.(jwt.MapClaims)
	if claims["iss"] != "EGZFS7M525" || claims["sub"] != "dev.ggid.auth.apple" || claims["aud"] != appleIssuer {
		t.Errorf("claims = %v", claims)
	}
	iat, exp := claims["iat"].(float64), claims["exp"].(float64)
	if want := (appleClientSecretLifetime + 30*time.Second).Seconds(); exp-iat != want {
		t.Errorf("lifetime = %v seconds, want %v", exp-iat, want)
	}
	if exp-iat > 15777000 { // Apple's six-month ceiling
		t.Errorf("lifetime exceeds Apple's six-month ceiling")
	}
}

func TestAppleClientSecret_TakenFromTheExchange(t *testing.T) {
	pemKey, _ := appleTestP8(t)
	m := newAppleMock(t)
	m.signIDToken(t, appleClaims())
	conn, err := NewAppleConnectorWithKey("dev.ggid.auth.apple", "EGZFS7M525", "D57NDZXMMB", pemKey)
	if err != nil {
		t.Fatalf("NewAppleConnectorWithKey: %v", err)
	}
	ac := conn.(*appleConnector)
	ac.config.Endpoint = m.endpoint()
	if _, err := ac.HandleFormCallback(mockCtx(m.ts.URL), url.Values{"code": {"c"}}, m.ts.URL+"/callback"); err != nil {
		t.Fatalf("HandleFormCallback: %v", err)
	}
	unparsed, _, err := jwt.NewParser().ParseUnverified(m.form.Get("client_secret"), jwt.MapClaims{})
	if err != nil {
		t.Fatalf("the token exchange did not carry a JWT client secret: %v", err)
	}
	if unparsed.Header["kid"] != "D57NDZXMMB" || unparsed.Header["alg"] != "ES256" {
		t.Errorf("client secret header = %v", unparsed.Header)
	}
}

func TestNewAppleConnectorWithKey_RejectsBadConfig(t *testing.T) {
	pemKey, _ := appleTestP8(t)
	rsaPEM := func() string {
		key := appleTestKey(t)
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}()
	cases := map[string]struct{ clientID, team, kid, key string }{
		"no client id":     {"", "TEAM", "KID", pemKey},
		"no team id":       {"dev.x", "", "KID", pemKey},
		"no key id":        {"dev.x", "TEAM", "", pemKey},
		"no private key":   {"dev.x", "TEAM", "KID", ""},
		"not pem":          {"dev.x", "TEAM", "KID", " definitely not a key "},
		"not an ES256 key": {"dev.x", "TEAM", "KID", rsaPEM},
	}
	for name, c := range cases {
		if _, err := NewAppleConnectorWithKey(c.clientID, c.team, c.kid, c.key); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestAppleClientSecret_NothingConfigured(t *testing.T) {
	ac := NewAppleConnector("dev.ggid.auth.apple", "").(*appleConnector)
	if _, err := ac.clientSecretNow(); err == nil {
		t.Fatal("expected an error when neither a key nor a pre-signed secret is configured")
	}
}
