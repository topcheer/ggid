package router

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

func TestProtectedAppRouter_AllowWithNoPolicy(t *testing.T) {
	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug:        "grafana",
		UpstreamURL: "http://localhost:3000",
		AuthMode:    "jwt",
	})

	// Start a test upstream server.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}))
	defer upstream.Close()

	router.RegisterApp(&ProtectedApp{
		Slug:        "test-app",
		UpstreamURL: upstream.URL,
		AuthMode:    "jwt",
	})

	req := httptest.NewRequest("GET", "/app/test-app/dashboard", nil)
	// (#198 R77) the /app/ path now requires a tenant claim (fail-closed) -
	// inject verified claims like the production JWTAuth chain does.
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{TenantID: "t-test", Subject: "u1"}))
	w := httptest.NewRecorder()
	handled := router.HandleRequest(w, req)

	if !handled {
		t.Fatal("should handle /app/ path")
	}
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestProtectedAppRouter_DenyOnPolicyFail(t *testing.T) {
	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug:        "admin",
		UpstreamURL: "http://localhost:8080",
		AuthMode:    "jwt",
		AccessPolicy: map[string]any{
			"conditions": map[string]any{
				"and": []any{
					map[string]any{"$user.role": "admin"},
				},
			},
		},
	})

	req := httptest.NewRequest("GET", "/app/admin/config", nil)
	req.Header.Set("X-User-Role", "viewer") // not admin
	w := httptest.NewRecorder()

	router.HandleRequest(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 deny, got %d", w.Code)
	}
}

func TestProtectedAppRouter_StepupOnDeviceNotTrusted(t *testing.T) {
	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug:        "secure",
		UpstreamURL: "http://localhost:9000",
		AuthMode:    "jwt",
		AccessPolicy: map[string]any{
			"conditions": map[string]any{
				"and": []any{
					map[string]any{"$security.device_trusted": true},
				},
			},
		},
	})

	req := httptest.NewRequest("GET", "/app/secure/data", nil)
	req.Header.Set("X-Device-Trusted", "false")
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{TenantID: "t-test", Subject: "u1"}))
	w := httptest.NewRecorder()

	router.HandleRequest(w, req)
	if w.Code != http.StatusPaymentRequired {
		t.Errorf("expected 402 stepup, got %d", w.Code)
	}
	if w.Header().Get("Require-MFA") != "true" {
		t.Error("should set Require-MFA header")
	}
}

func TestProtectedAppRouter_NotAnAppPath(t *testing.T) {
	router := NewProtectedAppRouter()
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	w := httptest.NewRecorder()
	handled := router.HandleRequest(w, req)
	if handled {
		t.Fatal("should not handle non-/app/ paths")
	}
}

func TestProtectedAppRouter_HeaderInjection(t *testing.T) {
	router := NewProtectedAppRouter()

	// Start upstream that echoes headers.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Got-User", r.Header.Get("X-GGID-User"))
		w.Header().Set("X-Got-Remote-Groups", r.Header.Get("Remote-Groups"))
		w.Header().Set("X-Got-Fwd-Email", r.Header.Get("X-Forwarded-Email"))
		w.Header().Set("X-Got-AuthReq-User", r.Header.Get("X-Auth-Request-User"))
		w.Header().Set("X-Got-Roles", r.Header.Get("X-GGID-Roles"))
		w.Header().Set("X-Got-Tenant", r.Header.Get("X-GGID-Tenant"))
		// (#861 R61) echo the six identity headers the ZTNA leg used to
		// forward verbatim to third-party upstreams.
		w.Header().Set("X-Got-Impersonated", r.Header.Get("X-Impersonated"))
		w.Header().Set("X-Got-Tenant-Verified", r.Header.Get("X-Tenant-Verified"))
		w.Header().Set("X-Got-User-Scopes", r.Header.Get("X-User-Scopes"))
		w.Header().Set("X-Got-User-Name", r.Header.Get("X-User-Name"))
		w.Header().Set("X-Got-Tier", r.Header.Get("X-Tier"))
		w.Header().Set("X-Got-API-Key", r.Header.Get("X-API-Key"))
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	router.RegisterApp(&ProtectedApp{
		Slug:        "echo",
		UpstreamURL: upstream.URL,
		AuthMode:    "jwt",
		InjectHeaders: []map[string]any{
			{"name": "X-WebAuth-User", "value": "$user.email"},
		},
	})

	// Create a fake JWT with matching claims (ExtractJWTClaims parses without verification).
	jwtPayload := `{"sub":"user-123","tenant_id":"tenant-456","email":"alice@example.com","roles":["admin","sre"],"scopes":["openid"]}`
	jwtB64 := base64.RawURLEncoding.EncodeToString([]byte(jwtPayload))
	fakeJWT := "eyJhbGciOiJSUzI1NiJ9." + jwtB64 + ".fake-sig"

	// Verified claims are supplied via context — since R226 P0 the router
	// never parses unsigned JWTs from the Authorization header. The
	// production path gets these claims from JWTAuth after signature
	// verification; the test injects them directly.
	req := httptest.NewRequest("GET", "/app/echo/", nil)
	req.Header.Set("Authorization", "Bearer "+fakeJWT)
	// Attempt to forge headers — must be stripped.
	req.Header.Set("X-GGID-User", "forged")
	req.Header.Set("X-User-ID", "forged-user")
	// (#469 leg e R265) oauth2-proxy ecosystem vocabulary must be stripped too.
	req.Header.Set("Remote-Groups", "forged-admins")
	req.Header.Set("X-Forwarded-Email", "forged@evil.example")
	req.Header.Set("X-Auth-Request-User", "forged-authreq")
	// (#861 R61) GGID identity vocabulary the ZTNA leg used to miss.
	req.Header.Set("X-Impersonated", "admin")
	req.Header.Set("X-Tenant-Verified", "true")
	req.Header.Set("X-User-Scopes", "platform:admin")
	req.Header.Set("X-User-Name", "forged-name")
	req.Header.Set("X-Tier", "enterprise")
	req.Header.Set("X-API-Key", "forged-key")
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{
		Subject:  "user-123",
		TenantID: "tenant-456",
		Email:    "alice@example.com",
		Roles:    []string{"admin", "sre"},
		Scopes:   []string{"openid"},
	}))

	w := httptest.NewRecorder()
	router.HandleRequest(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Header().Get("X-Got-User") != "user-123" {
		t.Errorf("expected user-123, got %s", w.Header().Get("X-Got-User"))
	}
	if w.Header().Get("X-Got-Roles") != "admin,sre" {
		t.Errorf("expected roles, got %s", w.Header().Get("X-Got-Roles"))
	}
	if w.Header().Get("X-Got-Tenant") != "tenant-456" {
		t.Errorf("expected tenant-456, got %s", w.Header().Get("X-Got-Tenant"))
	}
	// (#469 leg e R265) forged oauth2-proxy ecosystem headers must NOT
	// reach the upstream app.
	if got := w.Header().Get("X-Got-Remote-Groups"); got != "" {
		t.Errorf("Remote-Groups must be stripped, got %q", got)
	}
	if got := w.Header().Get("X-Got-Fwd-Email"); got != "" {
		t.Errorf("X-Forwarded-Email must be stripped, got %q", got)
	}
	if got := w.Header().Get("X-Got-AuthReq-User"); got != "" {
		t.Errorf("X-Auth-Request-User must be stripped, got %q", got)
	}
	// (#861 R61) the six headers the shared spoofable list added to this
	// leg must not reach the third-party upstream.
	for name, got := range map[string]string{
		"X-Impersonated":    w.Header().Get("X-Got-Impersonated"),
		"X-Tenant-Verified": w.Header().Get("X-Got-Tenant-Verified"),
		"X-User-Scopes":     w.Header().Get("X-Got-User-Scopes"),
		"X-User-Name":       w.Header().Get("X-Got-User-Name"),
		"X-Tier":            w.Header().Get("X-Got-Tier"),
		"X-API-Key":         w.Header().Get("X-Got-API-Key"),
	} {
		if got != "" {
			t.Errorf("%s must be stripped at the ZTNA leg, upstream saw %q", name, got)
		}
	}
}

func TestProtectedAppRouter_HotReload(t *testing.T) {
	router := NewProtectedAppRouter()

	// Register app.
	router.RegisterApp(&ProtectedApp{
		Slug:        "jenkins",
		UpstreamURL: "http://localhost:8080",
	})
	if _, ok := router.GetApp("jenkins"); !ok {
		t.Fatal("app should be registered")
	}

	// Unregister (hot reload: app deleted).
	router.UnregisterApp("jenkins")
	if _, ok := router.GetApp("jenkins"); ok {
		t.Fatal("app should be unregistered")
	}
}

// (#198 R77) a caller token WITHOUT a tenant claim must be rejected on the
// protected-app path: the old guard skipped the cross-tenant check whenever
// either side was empty, so a tid-less token could reach any tenant's app.
func TestProtectedApp_TenantlessTokenRejected(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK) // must never be reached
	}))
	defer upstream.Close()

	router := NewProtectedAppRouter()
	router.RegisterApp(&ProtectedApp{
		Slug: "internal-echo", UpstreamURL: upstream.URL, AuthMode: "jwt",
		TenantID: "tenant-456",
	})

	req := httptest.NewRequest("GET", "/app/internal-echo/", nil)
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{
		Subject: "user-123", Email: "a@example.com", // no TenantID
		Roles: []string{"admin"}, Scopes: []string{"openid"},
	}))
	w := httptest.NewRecorder()
	router.HandleRequest(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("#198: tenant-less token must be denied with 403, got %d (body: %s)", w.Code, w.Body.String())
	}
}
