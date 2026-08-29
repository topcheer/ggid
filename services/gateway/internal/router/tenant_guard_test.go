package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// withClaims injects signature-verified-style claims into the request
// context, mirroring what JWTAuth does in production (R226: ExtractJWTClaims
// reads only from context, never from raw headers).
func withClaims(r *http.Request, c middleware.JWTCClaims) *http.Request {
	return r.WithContext(middleware.WithVerifiedClaims(r.Context(), c))
}

// #3 regression: tenant DELETE without platform:admin scope must be rejected
// with 403 before any DB work.
func TestTenantDelete_RequiresPlatformAdminScope(t *testing.T) {
	gw := &Gateway{cfg: &config.Config{}}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/tenants/some-tenant", nil)
	req = withClaims(req, middleware.JWTCClaims{Subject: "u1", TenantID: "t1", Scopes: []string{"openid", "profile"}})
	w := httptest.NewRecorder()
	gw.handleTenantDetail(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin DELETE, got %d (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "platform:admin") {
		t.Errorf("error body should mention platform:admin, got %s", w.Body.String())
	}
}

// #3 regression: platform-admin passes the scope gate (no DB configured, so
// the request proceeds to the DB stage and returns 503 - never 403).
func TestTenantDelete_PlatformAdminPassesScopeGate(t *testing.T) {
	gw := &Gateway{cfg: &config.Config{}} // DatabaseURL empty
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/tenants/some-tenant", nil)
	req = withClaims(req, middleware.JWTCClaims{Subject: "admin", TenantID: "t1", Scopes: []string{"openid", "platform:admin"}})
	w := httptest.NewRecorder()
	gw.handleTenantDetail(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatal("platform:admin caller must not be rejected by the scope gate")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 (no DB configured) after passing scope gate, got %d", w.Code)
	}
}

// #3 regression: tenant list without platform:admin scope must be rejected.
func TestTenantList_RequiresPlatformAdminScope(t *testing.T) {
	gw := &Gateway{cfg: &config.Config{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants", nil)
	req = withClaims(req, middleware.JWTCClaims{Subject: "u1", TenantID: "t1", Scopes: []string{"openid"}})
	w := httptest.NewRecorder()
	gw.handleTenantList(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin tenant list, got %d", w.Code)
	}
}

// #3 regression: missing tenant id is rejected with 400.
func TestTenantDetail_EmptyID(t *testing.T) {
	gw := &Gateway{cfg: &config.Config{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/", nil)
	w := httptest.NewRecorder()
	gw.handleTenantDetail(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing tenant id, got %d", w.Code)
	}
}
