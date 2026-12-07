package router

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
	"github.com/golang-jwt/jwt/v5"
)

const (
	testIssuer   = "https://auth.test.example"
	testAudience = "ggid" // production GATEWAY_JWT_AUDIENCE (values-k3s.yaml)
)

// echoBackend stands in for the oauth / identity services. It records what
// reached it and emulates the oauth service's userinfo posture: a request
// WITHOUT a bearer token is 401, so a token the gateway stripped shows up as
// a 401 from the backend, while a token the gateway forwarded is a 200.
type echoBackend struct {
	mu    sync.Mutex
	calls []string // "METHOD path | authorization=<present|absent>"
}

func newEchoBackend(t *testing.T) (*echoBackend, string) {
	t.Helper()
	b := &echoBackend{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := "absent"
		if r.Header.Get("Authorization") != "" {
			auth = "present"
		}
		b.mu.Lock()
		b.calls = append(b.calls, r.Method+" "+r.URL.Path+" | authorization="+auth)
		b.mu.Unlock()
		if auth == "absent" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return b, srv.URL
}

func (b *echoBackend) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

// newUserInfoGateway builds a gateway with production-like issuer/audience in
// front of the echo backend, with a JWKS the test controls (testAdminKey).
func newUserInfoGateway(t *testing.T) (*Gateway, *echoBackend) {
	t.Helper()
	backend, url := newEchoBackend(t)
	cfg := config.Default()
	cfg.JWTIssuer = testIssuer
	cfg.JWTAudience = testAudience
	cfg.Routes = map[string]string{
		"/api/v1/oauth": url,
		"/api/v1/users": url,
	}
	return New(cfg, mustTestJWKS(t)), backend
}

// signRouterToken signs claims with the shared test key under the JWKS kid,
// i.e. a token "minted by the configured issuer".
func signRouterToken(t *testing.T, gw *Gateway, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = gw.jwks.KeyID()
	s, err := token.SignedString(testAdminKey)
	if err != nil {
		t.Fatalf("sign router test token: %v", err)
	}
	return s
}

// routerAccessClaims mirrors an access token minted by our oauth service for a
// public client: aud = client_id, no client_id claim, jti present, no nonce.
func routerAccessClaims(aud string) jwt.MapClaims {
	return jwt.MapClaims{
		"iss":         testIssuer,
		"sub":         "550e8400-e29b-41d4-a716-446655440000",
		"aud":         aud,
		"iat":         time.Now().Add(-time.Minute).Unix(),
		"exp":         time.Now().Add(time.Hour).Unix(),
		"jti":         "jti-router-1",
		"tenant_id":   "tenant-abc",
		"scope":       "openid profile",
		"permissions": []string{},
		"roles":       []string{"Viewer"},
	}
}

// serveGateway drives the PRODUCTION handler chain (gw.Handler(), the mount
// main.go uses), not the raw Gateway.ServeHTTP router - only Handler() wraps
// the inner handler in buildAuthChain, so ServeHTTP alone would bypass JWTAuth.
func serveGateway(gw *Gateway, method, path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	gw.Handler().ServeHTTP(w, req)
	return w
}

// Acceptance: a client-audience access token passes the gateway on
// GET /api/v1/oauth/userinfo and reaches the oauth service intact.
func TestRouter_UserInfo_AcceptsClientAudienceAccessToken(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	token := signRouterToken(t, gw, routerAccessClaims("gcid_public_app"))

	w := serveGateway(gw, http.MethodGet, middleware.UserInfoPath, token)
	if w.Code != http.StatusOK {
		t.Fatalf("client-audience access token must pass GET %s through the gateway, got %d: %s", middleware.UserInfoPath, w.Code, w.Body.String())
	}
	calls := backend.snapshot()
	if len(calls) != 1 || calls[0] != "GET /api/v1/oauth/userinfo | authorization=present" {
		t.Fatalf("backend must have received the verified bearer exactly once, got %v", calls)
	}
}

// Acceptance: the SAME token is still rejected by another audience-checked
// protected route (never reaches the backend).
func TestRouter_ProtectedRoute_RejectsClientAudienceAccessToken(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	token := signRouterToken(t, gw, routerAccessClaims("gcid_public_app"))

	w := serveGateway(gw, http.MethodGet, "/api/v1/users", token)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("client-audience access token must stay rejected on /api/v1/users, got %d: %s", w.Code, w.Body.String())
	}
	if calls := backend.snapshot(); len(calls) != 0 {
		t.Fatalf("gateway must short-circuit before the backend, got calls %v", calls)
	}

	// A sibling oauth route that is NOT public keeps the stock check too.
	w = serveGateway(gw, http.MethodGet, "/api/v1/oauth/clients", token)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("client-audience access token must stay rejected on /api/v1/oauth/clients, got %d", w.Code)
	}
	if calls := backend.snapshot(); len(calls) != 0 {
		t.Fatalf("gateway must short-circuit before the backend, got calls %v", calls)
	}
}

// The relaxation is bound to the exact path + GET: a sub-path is not even a
// public route (required=true -> gateway 401), and POST userinfo runs the
// stock optional check (token stripped -> backend 401).
func TestRouter_UserInfo_RelaxationIsExactPathAndGET(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	token := signRouterToken(t, gw, routerAccessClaims("gcid_public_app"))

	for _, path := range []string{middleware.UserInfoPath + "/extra", middleware.UserInfoPath + "/"} {
		w := serveGateway(gw, http.MethodGet, path, token)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s must keep the stock audience check (401), got %d", path, w.Code)
		}
	}
	if calls := backend.snapshot(); len(calls) != 0 {
		t.Fatalf("sub-paths must be rejected by the gateway, got backend calls %v", calls)
	}

	w := serveGateway(gw, http.MethodPost, middleware.UserInfoPath, token)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("POST %s is not relaxed: token must be stripped and the backend must 401, got %d", middleware.UserInfoPath, w.Code)
	}
	calls := backend.snapshot()
	if len(calls) != 1 || calls[0] != "POST /api/v1/oauth/userinfo | authorization=absent" {
		t.Fatalf("POST userinfo must reach the backend WITHOUT the stripped token, got %v", calls)
	}
}

// Unchanged validation on the relaxed route: ID tokens, expired, wrong issuer
// and forged tokens are stripped by the gateway (backend sees no bearer).
func TestRouter_UserInfo_RejectsIDTokenAndInvalidTokens(t *testing.T) {
	gw, _ := newUserInfoGateway(t)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	idToken := signRouterToken(t, gw, jwt.MapClaims{
		"iss": testIssuer, "sub": "user-123", "aud": "gcid_public_app",
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": "n-1", "tenant_id": "tenant-abc",
	})
	expired := signRouterToken(t, gw, func() jwt.MapClaims {
		c := routerAccessClaims("gcid_public_app")
		c["exp"] = time.Now().Add(-time.Hour).Unix()
		return c
	}())
	wrongIssuer := signRouterToken(t, gw, func() jwt.MapClaims {
		c := routerAccessClaims("gcid_public_app")
		c["iss"] = "https://evil.example"
		return c
	}())
	forged := jwt.NewWithClaims(jwt.SigningMethodRS256, routerAccessClaims("gcid_public_app"))
	forged.Header["kid"] = gw.jwks.KeyID()
	forgedStr, err := forged.SignedString(otherKey)
	if err != nil {
		t.Fatalf("sign forged: %v", err)
	}

	cases := map[string]string{
		"ID token (nonce)":     idToken,
		"expired access token": expired,
		"wrong issuer":         wrongIssuer,
		"bad signature":        forgedStr,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			// Fresh gateway + backend per case so the call log is unambiguous.
			gw2, backend := newUserInfoGateway(t)
			w := serveGateway(gw2, http.MethodGet, middleware.UserInfoPath, token)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s must not pass GET %s, got %d", name, middleware.UserInfoPath, w.Code)
			}
			if calls := backend.snapshot(); len(calls) != 1 || calls[0] != "GET /api/v1/oauth/userinfo | authorization=absent" {
				t.Errorf("%s: gateway must strip the token before the backend, got %v", name, calls)
			}
		})
	}
}

// Control: a configured-audience token keeps working on userinfo as before.
func TestRouter_UserInfo_StillAcceptsConfiguredAudienceToken(t *testing.T) {
	gw, backend := newUserInfoGateway(t)
	token := signRouterToken(t, gw, routerAccessClaims(testAudience))

	w := serveGateway(gw, http.MethodGet, middleware.UserInfoPath, token)
	if w.Code != http.StatusOK {
		t.Fatalf("configured-audience token must keep passing GET %s, got %d", middleware.UserInfoPath, w.Code)
	}
	if calls := backend.snapshot(); len(calls) != 1 || calls[0] != "GET /api/v1/oauth/userinfo | authorization=present" {
		t.Fatalf("backend must have received the bearer, got %v", calls)
	}
}

// The middleware constant and the router's public exact-path list must name
// the same route, otherwise the variant would never engage on the proxy path.
func TestRouter_UserInfoPathMatchesPublicExactPath(t *testing.T) {
	if !publicExactPaths[middleware.UserInfoPath] {
		t.Errorf("%q must be a public exact path (publicPaths) for the userinfo variant to be reachable", middleware.UserInfoPath)
	}
	if middleware.UserInfoMethod != http.MethodGet {
		t.Errorf("userinfo relaxation is decided for GET only, got %q", middleware.UserInfoMethod)
	}
}
