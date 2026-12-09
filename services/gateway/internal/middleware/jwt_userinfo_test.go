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
// allow-list still applies when the client-audience rule is in play.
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
// present, no nonce) is accepted on GET userinfo, required or not, and
// its verified identity reaches the backend.
func TestJWTAuth_AcceptsClientAudienceAccessTokenOnUserInfo(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	for _, required := range []bool{true, false} {
		res := runJWT(t, JWTAuth(jwks, required, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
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

// A client-audience access token is accepted by plain JWTAuth on every route:
// the end-user routes an app calls with the token it received from the token
// endpoint must work, with the verified identity injected (sub, tenant, jti).
func TestJWTAuth_AcceptsClientAudienceAccessTokenOnEndUserRoutes(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/auth/me"},
		{http.MethodPost, "/api/v1/auth/account/delete"},
		{http.MethodPost, "/api/v1/self-service/privacy/delete-account"},
		{http.MethodGet, UserInfoPath},
	}
	for _, rt := range routes {
		for _, required := range []bool{true, false} {
			res := runJWT(t, JWTAuth(jwks, required, "test-issuer", "ggid"), rt.method, rt.path, token)
			if !res.called || res.status != http.StatusOK {
				t.Errorf("required=%v %s %s: client-audience access token must be accepted, called=%v status=%d", required, rt.method, rt.path, res.called, res.status)
				continue
			}
			if !res.userOK || res.jti != "jti-access-1" || !res.tenantOK {
				t.Errorf("required=%v %s %s: verified identity must be injected, userOK=%v jti=%q tenantOK=%v", required, rt.method, rt.path, res.userOK, res.jti, res.tenantOK)
			}
		}
	}
}

// Authentication is not authorization: the same token, which carries no admin
// scope, is stopped with 403 by RequireAdminScope on admin routes and never
// reaches the backend; with an admin scope in the token it passes.
func TestJWTAuth_ClientAudienceTokenStillNeedsAdminScope(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	endUser := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))
	admin := signTestToken(t, priv, withClaim(userinfoAccessClaims("gcid_public_app"), "scope", "openid tenant:admin"))

	adminRoutes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/users"},
		{http.MethodPost, "/api/v1/oauth/clients"},
	}
	for _, rt := range adminRoutes {
		// Same order as the router's auth chain: JWTAuth first (it puts the
		// verified claims in the context), RequireAdminScope second.
		chain := func(n http.Handler) http.Handler {
			return JWTAuth(jwks, true, "test-issuer", "ggid")(RequireAdminScope(n))
		}
		res := runJWT(t, chain, rt.method, rt.path, endUser)
		if res.called || res.status != http.StatusForbidden {
			t.Errorf("%s %s without admin scope: must be 403 and not reach the backend, called=%v status=%d", rt.method, rt.path, res.called, res.status)
		}
		res = runJWT(t, chain, rt.method, rt.path, admin)
		if !res.called || res.status != http.StatusOK {
			t.Errorf("%s %s with tenant:admin scope: must be accepted, called=%v status=%d", rt.method, rt.path, res.called, res.status)
		}
	}
}

// A token carrying the configured audience is accepted on any path - the
// client-audience rule only ever adds an alternative.
func TestJWTAuth_AcceptsConfiguredAudienceOnAnyPath(t *testing.T) {
	priv, jwks := setupTestJWKS(t)

	tokens := map[string]string{
		"aud=ggid":          signTestToken(t, priv, userinfoAccessClaims("ggid")),
		"aud=[other, ggid]": signTestToken(t, priv, userinfoAccessClaims("other-api", "ggid")),
	}
	for tName, token := range tokens {
		for _, path := range []string{UserInfoPath, "/api/v1/auth/me", "/api/v1/users"} {
			res := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, path, token)
			if !res.called || res.status != http.StatusOK {
				t.Errorf("%s GET %s: configured-audience token must be accepted, called=%v status=%d", tName, path, res.called, res.status)
			}
		}
	}
}

// Everything that is NOT a client-audience access token keeps being rejected
// by JWTAuth: the validations (issuer, time, signature, alg) are unchanged,
// and ID-token-shaped tokens never pass.

func TestJWTAuth_RejectsNonAccessAndInvalidTokens(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	otherPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate second key: %v", err)
	}

	access := userinfoAccessClaims("gcid_public_app")
	idToken := userinfoIDClaims("gcid_public_app")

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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), tc.method, tc.path, tc.token)
			if res.called || res.status != http.StatusUnauthorized {
				t.Errorf("%s %s must be rejected by JWTAuth: called=%v status=%d", tc.method, tc.path, res.called, res.status)
			}
		})
	}
}

// Parity, not endorsement: two edge behaviours of the parse path are pinned
// here so the audience rule (configured audience OR client-audience access
// token, checked after parsing) cannot change them silently - (a) jwt/v5 does
// not verify a future `iat` by default, (b) JWKSClient.GetKey falls back to the
// static key after a kid miss (R152).
func TestJWTAuth_AudienceRuleLeavesIatAndKidHandlingUnchanged(t *testing.T) {
	priv, jwks := setupTestJWKS(t)

	tokens := map[string]string{
		"iat in future":           signTestToken(t, priv, withClaim(userinfoAccessClaims("ggid"), "iat", time.Now().Add(time.Hour).Unix())),
		"unknown kid, static key": signWithKid(t, priv, "rotated-out-kid", userinfoAccessClaims("ggid")),
	}
	for name, token := range tokens {
		res := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, UserInfoPath, token)
		if !res.called || res.status != http.StatusOK {
			t.Errorf("%q: pinned parse behaviour must be unchanged, called=%v status=%d", name, res.called, res.status)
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
func TestJWTAuth_ClientAudienceTokenIsBoundToItsClientID(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	mw := JWTAuth(jwks, true, "test-issuer", "ggid")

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
func TestJWTAuth_FailClosedStripsTokenAndIdentity(t *testing.T) {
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
	chain := TenantResolver("")(JWTAuth(jwks, false, "test-issuer", "ggid")(inner))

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

// A client_credentials token (M2M: no user behind it, sub is the nil UUID) has
// the same shape as a client-audience access token. It keeps the behaviour it
// had before that rule left userinfo: it passes the userinfo request, and on
// every other route it is held to the configured audience.
func TestJWTAuth_ClientCredentialsTokenKeepsTheStockRuleOutsideUserInfo(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	nilSubject := "00000000-0000-0000-0000-000000000000"

	for _, required := range []bool{true, false} {
		chain := JWTAuth(jwks, required, "test-issuer", "ggid")

		res := runJWT(t, chain, http.MethodGet, UserInfoPath, signTestToken(t, priv, withClaim(userinfoAccessClaims("gcid_m2m_client"), "sub", nilSubject)))
		if !res.called || res.status != http.StatusOK || !res.authHeld {
			t.Errorf("required=%v: userinfo behaviour is unchanged for a client_credentials token, called=%v status=%d authHeld=%v", required, res.called, res.status, res.authHeld)
		}

		// The same claims on an end-user route: rejected (401 when required,
		// stripped and anonymous otherwise), never authenticated.
		res = runJWT(t, chain, http.MethodGet, "/api/v1/auth/me", signTestToken(t, priv, withClaim(userinfoAccessClaims("gcid_m2m_client"), "sub", nilSubject)))
		if res.authHeld || res.userOK || res.jti != "" || res.tenantOK {
			t.Errorf("required=%v: client_credentials token must not be authenticated outside userinfo, authHeld=%v userOK=%v jti=%q tenantOK=%v", required, res.authHeld, res.userOK, res.jti, res.tenantOK)
		}
		if required && (res.called || res.status != http.StatusUnauthorized) {
			t.Errorf("required=%v: must be a 401, called=%v status=%d", required, res.called, res.status)
		}
		if !required && (!res.called || res.status != http.StatusOK) {
			t.Errorf("required=%v: optional chain must pass through anonymously, called=%v status=%d", required, res.called, res.status)
		}
	}

	// A token with no subject at all is not a user's token either.
	res := runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, "/api/v1/auth/me", signTestToken(t, priv, withoutClaim(userinfoAccessClaims("gcid_public_app"), "sub")))
	if res.called || res.status != http.StatusUnauthorized {
		t.Errorf("no subject: must stay rejected outside userinfo, called=%v status=%d", res.called, res.status)
	}

	// Control: the same token shape WITH a user subject is what the
	// client-audience rule admits on the end-user route.
	res = runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, "/api/v1/auth/me", signTestToken(t, priv, userinfoAccessClaims("gcid_m2m_client")))
	if !res.called || res.status != http.StatusOK || !res.userOK {
		t.Errorf("control: user access token must pass on an end-user route, called=%v status=%d userOK=%v", res.called, res.status, res.userOK)
	}

	// Control: with the configured audience the token was, and stays, valid on
	// any route whatever its subject says. The subject requirement belongs to
	// the client-audience alternative only.
	res = runJWT(t, JWTAuth(jwks, true, "test-issuer", "ggid"), http.MethodGet, "/api/v1/auth/me", signTestToken(t, priv, withClaim(userinfoAccessClaims("ggid"), "sub", nilSubject)))
	if !res.called || res.status != http.StatusOK {
		t.Errorf("configured audience: the stock rule does not look at sub, called=%v status=%d", res.called, res.status)
	}
}

func TestIsUserAccessToken(t *testing.T) {
	cases := map[string]struct {
		sub any
		ok  bool
	}{
		"user id":        {"550e8400-e29b-41d4-a716-446655440000", true},
		"nil UUID (M2M)": {"00000000-0000-0000-0000-000000000000", false},
		"empty":          {"", false},
		"missing":        {nil, false},
		"non-string":     {42, false},
	}
	for name, tc := range cases {
		claims := jwt.MapClaims{"jti": "jti-1", "aud": "gcid_public_app"}
		if tc.sub != nil {
			claims["sub"] = tc.sub
		}
		if got := isUserAccessToken(claims); got != tc.ok {
			t.Errorf("%s: isUserAccessToken=%v, want %v", name, got, tc.ok)
		}
	}
}

// With no configured audience there is no audience check at all
// (pre-existing behaviour, unchanged).
func TestJWTAuth_NoConfiguredAudienceSkipsAudienceCheck(t *testing.T) {
	priv, jwks := setupTestJWKS(t)
	token := signTestToken(t, priv, userinfoAccessClaims("gcid_public_app"))

	res := runJWT(t, JWTAuth(jwks, true, "test-issuer", ""), http.MethodGet, UserInfoPath, token)
	if !res.called || res.status != http.StatusOK {
		t.Errorf("without configured audience there is no audience check: called=%v status=%d", res.called, res.status)
	}
}
