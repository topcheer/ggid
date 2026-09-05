package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#347 R162) Usage records must key off the VERIFIED tenant claim only.
// The old tenantIDFromRequest read a metering-private context key (dead -
// its only setter had zero callers) and fell back to the raw X-Tenant-ID
// header, so every record (401s included, APIMetering ran pre-auth) was
// keyed by whatever tenant the unauthenticated caller named.
func TestTenantIDFromRequest_VerifiedContextOnly(t *testing.T) {
	// Verified tenant via the shared TenantIDKey (JWTAuth/apikey write site).
	r := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	r = r.WithContext(context.WithValue(r.Context(), TenantIDKey, "11111111-1111-1111-1111-111111111111"))
	// Even WITH a forged header, the verified context wins.
	r.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	if got := tenantIDFromRequest(r); got != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("verified context must win over header, got %q", got)
	}
}

func TestTenantIDFromRequest_ForgedHeaderIgnored(t *testing.T) {
	// Unauthenticated request claiming a victim tenant: the header must NOT
	// be trusted - attribution falls to "anonymous".
	r := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	r.Header.Set("X-Tenant-ID", "33333333-3333-3333-3333-333333333333")
	if got := tenantIDFromRequest(r); got != "anonymous" {
		t.Fatalf("unverified X-Tenant-ID must not be trusted, got %q", got)
	}
}

func TestTenantIDFromRequest_AnonymousDefault(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	if got := tenantIDFromRequest(r); got != "anonymous" {
		t.Fatalf("no tenant anywhere must yield anonymous, got %q", got)
	}
}
