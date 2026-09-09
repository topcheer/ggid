package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#53 R254 coverage gap, identified by sa-151) CheckConsent sat in
// buildAuthChain with zero dedicated tests. Every reachable branch is
// DB-free, so this pins the branch lattice without a database.

func consentFinal(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func TestCheckConsent_ExemptPathPasses(t *testing.T) {
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/healthz", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("exempt path must pass through, got %d", w.Code)
	}
}

func TestCheckConsent_NoClaimsPasses(t *testing.T) {
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/api/v1/users", nil) // no claims in ctx
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unauthenticated must pass to downstream auth, got %d", w.Code)
	}
}

func TestCheckConsent_NoTenantHeaderPasses(t *testing.T) {
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{Subject: "u1"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("missing X-Tenant-ID must pass (RLS isolates), got %d", w.Code)
	}
}

func TestCheckConsent_TenantAdminPasses(t *testing.T) {
	// Non-platform-admin: consent gate intentionally passes through (RLS
	// handles isolation at the DB layer).
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set("X-Tenant-ID", "t2")
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
		Subject: "u1", TenantID: "t1", Scopes: []string{"tenant:admin"},
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant admin must pass through, got %d", w.Code)
	}
}

func TestCheckConsent_PlatformAdminOwnTenantPasses(t *testing.T) {
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set("X-Tenant-ID", "t1")
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
		Subject: "u1", TenantID: "t1", Scopes: []string{"platform:admin"},
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("platform admin on own tenant must pass, got %d", w.Code)
	}
}

func TestCheckConsent_PlatformAdminCrossTenantBreakGlassPasses(t *testing.T) {
	// Cross-tenant platform access is break-glass: still passes (audited
	// separately) - the pin documents the deliberate fail-open shape.
	h := CheckConsent("postgres://invalid")(http.HandlerFunc(consentFinal))
	req := httptest.NewRequest("GET", "/api/v1/tenants/t2/users", nil)
	req.Header.Set("X-Tenant-ID", "t2")
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
		Subject: "u1", TenantID: "t1", Scopes: []string{"platform:admin"},
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("platform admin cross-tenant break-glass must pass (audited), got %d", w.Code)
	}
}
