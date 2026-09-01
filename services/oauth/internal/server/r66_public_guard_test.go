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
	req.Header.Set("X-Is-Admin", "true")
	w := httptest.NewRecorder()
	handleJWKSRotateWithKP(w, req, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for verified admin (nil kp reports disabled), got %d", w.Code)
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
