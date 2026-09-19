package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// (#925 R48) X-User-ID / X-Tenant-ID are not identity on the direct port
// (r215/r245/r246 convention). handleSessions previously trusted the header
// unconditionally: a direct caller could list or revoke sessions as any user.
func TestHandleSessions_HeaderSpoofNoToken_R925(t *testing.T) {
	h := New(nil)
	h.registerRoutes()

	// Spoofed X-User-ID + no Authorization: previously listed sessions AS
	// the spoofed user (header won before the JWT fallback); must be 401.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions", nil)
	req.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed X-User-ID without token: got %d want 401 (#925)", rr.Code)
	}

	// No identity at all: 401 (not 400 "user_id is required").
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions", nil))
	if rr2.Code != http.StatusUnauthorized {
		t.Fatalf("no identity: got %d want 401 (#925)", rr2.Code)
	}

	// DELETE leg: previously required only the two forgeable headers; the
	// verified-identity gate now runs before the method switch. (The mux
	// routes the /sessions/ prefix subtree to handleSessionReevaluate, so
	// the revoke branch is exercised via direct handler invocation.)
	req3 := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/sessions/22222222-2222-2222-2222-222222222222", nil)
	req3.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	req3.Header.Set("X-Tenant-ID", "33333333-3333-3333-3333-333333333333")
	rr3 := httptest.NewRecorder()
	h.handleSessions(rr3, req3)
	if rr3.Code != http.StatusUnauthorized {
		t.Fatalf("DELETE with spoofed headers, no token: got %d want 401 (#925)", rr3.Code)
	}

	// (#925 R48) exact-path DELETE must 404 (previously a fixed-offset
	// slice on a 22-char path panicked). Identity gate first: no token.
	req4 := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/sessions", nil)
	rr4 := httptest.NewRecorder()
	h.handleSessions(rr4, req4)
	if rr4.Code != http.StatusUnauthorized {
		t.Fatalf("exact-path DELETE without token: got %d want 401 (#925)", rr4.Code)
	}
}

// (#925 R48) tenantIDFromClaimsOrHeader is claims-only: the X-Tenant-ID
// header fallback let valid-token holders pivot tenants via a forgeable
// header. All tokens issued by this service carry tenant_id.
func TestTenantIDFromClaimsOrHeader_ClaimsOnly_R925(t *testing.T) {
	good := uuid.NewString()
	tid, err := tenantIDFromClaimsOrHeader(jwt.MapClaims{"tenant_id": good}, nil)
	if err != nil || tid.String() != good {
		t.Fatalf("valid claim: tid=%s err=%v", tid, err)
	}

	// Missing claim + spoofed header: previously parsed the header; must
	// now fail closed.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Tenant-ID", good)
	if _, err := tenantIDFromClaimsOrHeader(jwt.MapClaims{}, req); err == nil {
		t.Fatal("missing claim must error even with X-Tenant-ID set (#925)")
	}

	// Invalid claim value: error.
	if _, err := tenantIDFromClaimsOrHeader(jwt.MapClaims{"tenant_id": "not-a-uuid"}, nil); err == nil {
		t.Fatal("invalid claim must error")
	}
}

// (#925 R48) handleWebAuthnListCredentials: a garbage X-Tenant-ID header
// was silently swallowed to uuid.Nil; must be an explicit 400.
func TestWebAuthnListCredentials_BadTenantHeader_R925(t *testing.T) {
	h := New(nil)
	h.registerRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/credentials", nil)
	req.Header.Set("X-Tenant-ID", "garbage")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-Tenant-ID: got %d want 400 (#925)", rr.Code)
	}
}
