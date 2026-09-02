package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#164 R66) JWKS rotation requires a gateway-verified admin identity - it
// used to be anonymously reachable via the unanchored publicPaths prefix.
func TestJWKSRotate_RequiresAdmin(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/jwks/rotate", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	handleJWKSRotateWithKP(w, req, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without admin identity, got %d", w.Code)
	}
}

func TestJWKSRotate_AdminAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/jwks/rotate", strings.NewReader(`{}`))
	// (#190 R75) only an exact platform:admin scope grants access - the
	// gateway sets X-Is-Admin:true for tenant:admin too, so the old
	// X-Is-Admin fast path let a tenant administrator rotate PLATFORM keys.
	req.Header.Set("X-Scopes", "openid,platform:admin")
	w := httptest.NewRecorder()
	handleJWKSRotateWithKP(w, req, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for verified platform admin (nil kp reports disabled), got %d", w.Code)
	}
}

// (#190 R75) tenant:admin must NOT reach platform-level JWKS rotation:
// the gateway sets X-Is-Admin:true for tenant:admin, so the old fast path
// elevated tenant administrators to platform key rotation.
func TestJWKSRotate_TenantAdminForbidden(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/jwks/rotate", strings.NewReader(`{}`))
	req.Header.Set("X-Is-Admin", "true")
	req.Header.Set("X-Scopes", "openid,tenant:admin")
	w := httptest.NewRecorder()
	handleJWKSRotateWithKP(w, req, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for tenant:admin (even with X-Is-Admin), got %d", w.Code)
	}
}

// (#164 R66) the token-events SSE stream carries all tenants' token/user
// events - anonymous subscription is now rejected.
func TestTokenEventStream_RequiresAdmin(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token-events/stream", nil)
	w := httptest.NewRecorder()
	handleTokenEventStream(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without admin identity, got %d", w.Code)
	}
}

// (#164 R66) batch introspection must enforce the same RFC 7662 client
// authentication as the single endpoints - it was an anonymous oracle.
func TestBatchIntrospect_RequiresClientAuth(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/introspect/batch",
		strings.NewReader(`{"token_ids":["abc"]}`))
	w := httptest.NewRecorder()
	handleBatchIntrospect(w, req, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without client credentials, got %d", w.Code)
	}
}
