package middleware

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// userinfoAccessClaims mirrors an ACCESS token our oauth service mints for a
// client (services/oauth/internal/service issueAccessTokenWithAMR): iss, sub,
// aud, iat, exp, jti, tenant_id, scope, permissions, roles. For public clients
// aud IS the client_id and there is NO client_id claim. With several auds the
// claim is emitted as an array (RFC 7519 §4.1.3).
func userinfoAccessClaims(aud ...string) jwt.MapClaims {
	var audClaim any
	switch len(aud) {
	case 0:
	case 1:
		audClaim = aud[0]
	default:
		audClaim = aud
	}
	claims := jwt.MapClaims{
		"iss":         "test-issuer",
		"sub":         "550e8400-e29b-41d4-a716-446655440000", // UUID: UserIDFromRequest parses it
		"iat":         time.Now().Add(-time.Minute).Unix(),
		"exp":         time.Now().Add(time.Hour).Unix(),
		"jti":         "jti-access-1",
		"tenant_id":   "tenant-abc",
		"scope":       "openid profile",
		"permissions": []string{},
		"roles":       []string{"Viewer"},
	}
	if audClaim != nil {
		claims["aud"] = audClaim
	}
	return claims
}

// userinfoIDClaims mirrors an ID token (issueIDToken): nonce is ALWAYS present
// (even when the RP sent none, i.e. empty string) and there is no jti.
func userinfoIDClaims(aud string) jwt.MapClaims {
	return jwt.MapClaims{
		"iss":       "test-issuer",
		"sub":       "550e8400-e29b-41d4-a716-446655440000",
		"aud":       aud,
		"iat":       time.Now().Add(-time.Minute).Unix(),
		"exp":       time.Now().Add(time.Hour).Unix(),
		"nonce":     "nonce-xyz",
		"tenant_id": "tenant-abc",
	}
}

func withClaim(claims jwt.MapClaims, key string, value any) jwt.MapClaims {
	out := make(jwt.MapClaims, len(claims)+1)
	for k, v := range claims {
		out[k] = v
	}
	out[key] = value
	return out
}

func withoutClaim(claims jwt.MapClaims, key string) jwt.MapClaims {
	out := make(jwt.MapClaims, len(claims))
	for k, v := range claims {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// signHS256Token signs claims with a shared secret, to prove the alg
// allow-list still applies to the userinfo variant.
func signHS256Token(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("secret-key"))
	if err != nil {
		t.Fatalf("failed to sign HS256 token: %v", err)
	}
	return s
}

// jwtRunResult is what the inner handler observed behind the JWT middleware.
type jwtRunResult struct {
	called   bool
	status   int
	authHeld bool // Authorization header still present downstream
	tenantOK bool
	userOK   bool
	jti      string
}

func runJWT(t *testing.T, chain func(http.Handler) http.Handler, method, path, token string) jwtRunResult {
	t.Helper()
	var res jwtRunResult
	handler := chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res.called = true
		res.authHeld = r.Header.Get("Authorization") != ""
		_, res.tenantOK = TenantIDFromRequest(r)
		_, res.userOK = UserIDFromRequest(r)
		res.jti, _ = JTIFromRequest(r)
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	res.status = w.Code
	return res
}

// A client-audience access token (aud = client_id, no client_id claim, jti
// present, no nonce) is accepted by the userinfo variant, required or not, and
// its verified identity reaches the backend.
func TestJWTAuthForUserInfo_AcceptsClientAudienceAccessToken(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	for _, required := range []bool{true, false} {
		res := runJWT(t, JWTAuthForUserInfo(jwks, required, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
		if !res.called || res.status != http.StatusOK {
			t.Errorf("required=%v: client-audience access token must pass GET %s, called=%v status=%d", required, UserInfoPath, res.called, res.status)
		}
		if !res.authHeld {
			t.Errorf("required=%v: verified Authorization header must reach the backend", required)
		}
		if !res.userOK || res.jti != "jti-access-1" {
			t.Errorf("required=%v: verified identity must be injected (sub/jti), userOK=%v jti=%q", required, res.userOK, res.jti)
		}
		if !res.tenantOK {
			t.Errorf("required=%v: verified tenant_id claim must be injected", required)
		}
	}
}

// The same token is rejected by plain JWTAuth with a configured audience:
// 401 when required, and fail-closed (stripped, no identity) when optional.
func TestJWTAuth_RejectsClientAudienceAccessToken(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	res := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
	if res.called || res.status != http.StatusUnauthorized {
		t.Errorf("plain JWTAuth(required) must 401 a client-audience token even on %s: called=%v status=%d", UserInfoPath, res.called, res.status)
	}

	res = runJWT(t, JWTAuth(jwks, false, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
	if !res.called || res.status != http.StatusOK {
		t.Fatalf("optional chain must pass through after a failed validation: called=%v status=%d", res.called, res.status)
	}
	if res.authHeld {
		t.Error("plain JWTAuth must strip the audience-rejected token before the backend")
	}
	if res.userOK || res.jti != "" || res.tenantOK {
		t.Errorf("plain JWTAuth must inject no identity for the rejected token: userOK=%v jti=%q tenantOK=%v", res.userOK, res.jti, res.tenantOK)
	}
}

// A token carrying the configured audience is accepted by BOTH variants, on
// any path - the relaxation only ever adds an alternative.
func TestJWTAuth_BothVariantsAcceptConfiguredAudience(t *testing.T) {
	priv, jwks := setupTestJWKS(t)

	tokens := map[string]string{
		"aud=ggid":          signTestToken(t, priv, userinfoAccessClaims("ggid")),
		"aud=[other, ggid]": signTestToken(t, priv, userinfoAccessClaims("other-api", "ggid")),
	}
	variants := map[string]func(http.Handler) http.Handler{
		"JWTAuth":            JWTAuth(jwks, true, "test-issuer", "ggid"),
		"JWTAuthForUserInfo": JWTAuthForUserInfo(jwks, true, "test-issuer", "ggid"),
	}
	for vName, mw := range variants {
		for tName, token := range tokens {
			for _, path := range []string{UserInfoPath, "/api/v1/users"} {
				res := runJWT(t, mw, http.MethodGet, path, token)
				if !res.called || res.status != http.StatusOK {
					t.Errorf("%s %s GET %s: configured-audience token must be accepted, called=%v status=%d", vName, tName, path, res.called, res.status)
				}
			}
		}
	}
}

// Everything that is NOT a client-audience access token keeps being rejected
// by the userinfo variant: the stock validations (issuer, time, signature,
// alg) are unchanged, ID-token-shaped tokens never pass, and the relaxation
// is confined to the exact GET userinfo path.
func TestJWTAuthForUserInfo_Rejections(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	otherPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate second key: %v", err)
	}

	access := userinfoAccessClaims("gcid_public_app")
	idToken := userinfoIDClaims("gcid_public_app")
	clientToken := signTestToken(t, priv, access)

	cases := []struct {
		name   string
		method string
		path   string
		token  string
	}{
		// Stock validations, unchanged.
		{"wrong issuer", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "iss", "https://evil.example"))},
		{"no issuer claim", http.MethodGet, UserInfoPath, signTestToken(t, priv, withoutClaim(access, "iss"))},
		{"expired", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "exp", time.Now().Add(-time.Hour).Unix()))},
		{"nbf in future", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "nbf", time.Now().Add(time.Hour).Unix()))},
		{"bad signature (other key, known kid)", http.MethodGet, UserInfoPath, signTestToken(t, otherPriv, access)},
		{"alg not in allow-list (HS256)", http.MethodGet, UserInfoPath, signHS256Token(t, access)},

		// ID tokens are distinguishable and must never be replayed as bearer tokens.
		{"ID token (nonce, no jti)", http.MethodGet, UserInfoPath, signTestToken(t, priv, idToken)},
		{"ID token with empty nonce", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(idToken, "nonce", ""))},
		{"access-shaped but carries nonce", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "nonce", ""))},
		{"access-shaped but carries at_hash", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "at_hash", "abc"))},
		{"access-shaped but carries c_hash", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "c_hash", "abc"))},
		{"access-shaped but token_use=id", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "token_use", "id"))},
		{"access-shaped but token_use non-string", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "token_use", 42))},

		// Not an access token we can identify.
		{"no jti", http.MethodGet, UserInfoPath, signTestToken(t, priv, withoutClaim(access, "jti"))},
		{"empty jti", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "jti", ""))},
		{"no aud", http.MethodGet, UserInfoPath, signTestToken(t, priv, userinfoAccessClaims())},
		{"empty aud string", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "aud", ""))},
		{"aud array of empty strings", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "aud", []string{""}))},
		{"aud wrong type", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "aud", 42))},
		{"client_id not among aud", http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(access, "client_id", "gcid_someone_else"))},

		// The relaxation is bound to the exact GET userinfo path.
		{"sub-path is not relaxed", http.MethodGet, UserInfoPath + "/extra", clientToken},
		{"sub-path (trailing slash) is not relaxed", http.MethodGet, UserInfoPath + "/", clientToken},
		{"POST userinfo is not relaxed", http.MethodPost, UserInfoPath, clientToken},
		{"other route is not relaxed", http.MethodGet, "/api/v1/users", clientToken},
		{"other oauth route is not relaxed", http.MethodGet, "/api/v1/oauth/clients", clientToken},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runJWT(t, JWTAuthForUserInfo(jwks, true, "test-issuer", "ggid"), tc.method, tc.path, tc.token)
			if res.called || res.status != http.StatusUnauthorized {
				t.Errorf("%s %s must be rejected by the userinfo variant: called=%v status=%d", tc.method, tc.path, res.called, res.status)
			}
		})
	}
}

// Parity, not endorsement: two edge behaviours were verified to be identical
// on the STOCK JWTAuth path before this variant existed - (a) jwt/v5 does not
// verify a future `iat` by default, (b) JWKSClient.GetKey falls back to the
// static key after a kid miss (R152). The userinfo variant shares that exact
// parse path, so it must stay neither stricter nor looser than stock here; a
// divergence in either direction would mean the audience option changed
// something it was not supposed to.
func TestJWTAuthForUserInfo_MatchesStockOnIatAndKidHandling(t *testing.T) {
	priv, jwks := setupTestJWKS(t)

	tokens := map[string]string{
		"iat in future":           signTestToken(t, priv, withClaim(userinfoAccessClaims("ggid"), "iat", time.Now().Add(time.Hour).Unix())),
		"unknown kid, static key": signWithKid(t, priv, "rotated-out-kid", userinfoAccessClaims("ggid")),
	}
	for name, token := range tokens {
		stock := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
		variant := runJWT(t, JWTAuthForUserInfo(jwks, true, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
		if stock.called != variant.called || stock.status != variant.status {
			t.Errorf("\"%s\" must behave identically on stock and userinfo variant: stock called=%v status=%d, variant called=%v status=%d",
				name, stock.called, stock.status, variant.called, variant.status)
		}
	}
}

// signWithKid signs with the given key but stamps an arbitrary kid header.
func signWithKid(t *testing.T, priv *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	s, err := token.SignedString(priv)
	if err != nil {
		t.Fatalf("failed to sign token: %v", err)
	}
	return s
}

// The device grant is the one minter that sets client_id; the relaxed rule
// binds it to aud when present.
func TestJWTAuthForUserInfo_ClientIDBinding(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	mw := JWTAuthForUserInfo(jwks, true, "test-issuer", "ggid")

	bound := signTestToken(t, priv, withClaim(userinfoAccessClaims("gcid_device_client"), "client_id", "gcid_device_client"))
	if res := runJWT(t, mw, http.MethodGet, UserInfoPath, bound); !res.called || res.status != http.StatusOK {
		t.Errorf("client_id present and contained in aud must be accepted: called=%v status=%d", res.called, res.status)
	}

	// aud as an array: the binding holds when the client is ANY of the audiences.
	boundArr := signTestToken(t, priv, withClaim(userinfoAccessClaims("other-api", "gcid_device_client"), "client_id", "gcid_device_client"))
	if res := runJWT(t, mw, http.MethodGet, UserInfoPath, boundArr); !res.called || res.status != http.StatusOK {
		t.Errorf("client_id contained in a multi-valued aud must be accepted: called=%v status=%d", res.called, res.status)
	}

	unbound := signTestToken(t, priv, withClaim(userinfoAccessClaims("other-api"), "client_id", "gcid_device_client"))
	if res := runJWT(t, mw, http.MethodGet, UserInfoPath, unbound); res.called || res.status != http.StatusUnauthorized {
		t.Errorf("client_id NOT contained in aud must be rejected: called=%v status=%d", res.called, res.status)
	}
}

// Fail-closed semantics are those of JWTAuth (#188 R74 / R226 P0): on the
// optional (public-path) chain a rejected token is stripped and the
// unverified tenant/user identity is cleared before the backend sees it.
func TestJWTAuthForUserInfo_FailClosedStripsTokenAndIdentity(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	forgedTenant := "99999999-9999-9999-9999-999999999999"

	idToken := signTestToken(t, priv, withClaim(userinfoIDClaims("gcid_public_app"), "tenant_id", forgedTenant))
	expired := signTestToken(t, priv, withClaim(userinfoAccessClaims("gcid_public_app"), "exp", time.Now().Add(-time.Hour).Unix()))

	var got jwtRunResult
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.called = true
		got.authHeld = r.Header.Get("Authorization") != ""
		_, got.tenantOK = TenantIDFromRequest(r)
		_, got.userOK = UserIDFromRequest(r)
		got.jti, _ = JTIFromRequest(r)
		w.WriteHeader(http.StatusOK)
	})
	chain := TenantResolver("")(JWTAuthForUserInfo(jwks, false, "test-issuer", "ggid")(inner))

	for name, token := range map[string]string{"ID token": idToken, "expired access token": expired} {
		req := httptest.NewRequest(http.MethodGet, UserInfoPath, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Tenant-ID", forgedTenant)
		w := httptest.NewRecorder()
		got = jwtRunResult{}
		chain.ServeHTTP(w, req)

		if !got.called || w.Code != http.StatusOK {
			t.Fatalf("%s: optional chain must pass through, called=%v status=%d", name, got.called, w.Code)
		}
		if got.authHeld {
			t.Errorf("%s: rejected Authorization must be stripped before the backend", name)
		}
		if got.tenantOK {
			t.Errorf("%s: unverified tenant must be cleared", name)
		}
		if got.userOK || got.jti != "" {
			t.Errorf("%s: no identity must be injected for a rejected token (userOK=%v jti=%q)", name, got.userOK, got.jti)
		}
	}
}

// With no configured audience the relaxation is moot: the variant behaves
// exactly like JWTAuth (no aud check at all).
func TestJWTAuthForUserInfo_NoConfiguredAudience_MatchesJWTAuth(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	for name, mw := range map[string]func(http.Handler) http.Handler{
		"JWTAuth":            JWTAuth(jwks, true, "test-issuer", ""),
		"JWTAuthForUserInfo": JWTAuthForUserInfo(jwks, true, "test-issuer", ""),
	} {
		res := runJWT(t, mw, http.MethodGet, UserInfoPath, token)
		if !res.called || res.status != http.StatusOK {
			t.Errorf("%s without configured audience must keep the stock behaviour: called=%v status=%d", name, res.called, res.status)
		}
	}
}

// Direct check of the acceptance predicate and the claim helpers.
func TestIsClientAudienceAccessToken(t *testing.T) {
	cases := []struct {
		name   string
		claims jwt.MapClaims
		want   bool
	}{
		{"access token, aud=client_id", userinfoAccessClaims("gcid_x"), true},
		{"access token, multi-valued aud", userinfoAccessClaims("a", "b"), true},
		{"access token, client_id in aud", withClaim(userinfoAccessClaims("gcid_x"), "client_id", "gcid_x"), true},
		{"ID token", userinfoIDClaims("gcid_x"), false},
		{"empty nonce marker", withClaim(userinfoAccessClaims("gcid_x"), "nonce", ""), false},
		{"token_use=access_token", withClaim(userinfoAccessClaims("gcid_x"), "token_use", "access_token"), true},
		{"token_use=id", withClaim(userinfoAccessClaims("gcid_x"), "token_use", "id"), false},
		{"no jti", withoutClaim(userinfoAccessClaims("gcid_x"), "jti"), false},
		{"client_id not in aud", withClaim(userinfoAccessClaims("gcid_x"), "client_id", "gcid_y"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isClientAudienceAccessToken(tc.claims, audienceClaim(tc.claims)); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAudienceClaim_Shapes(t *testing.T) {
	cases := []struct {
		name string
		aud  any
		want []string
	}{
		{"string", "a", []string{"a"}},
		{"[]any", []any{"a", "b"}, []string{"a", "b"}},
		{"[]string", []string{"a", "b"}, []string{"a", "b"}},
		{"mixed []any keeps strings", []any{"a", 1, "b"}, []string{"a", "b"}},
		{"empty strings dropped", []any{"", "a", ""}, []string{"a"}},
		{"missing", nil, nil},
		{"wrong type", 42, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := audienceClaim(jwt.MapClaims{"aud": tc.aud})
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}
