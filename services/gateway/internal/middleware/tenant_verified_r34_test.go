package middleware

// (#599 R34) TenantIDKey alone is NOT proof of a vouched tenant: the
// pre-auth TenantResolver writes the raw client hint into it on public
// paths. Security decisions must gate on TenantVerifiedFromRequest.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTenantVerifiedFromRequest(t *testing.T) {
	// anonymous hint path: tenant present but NOT verified
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/verify", nil)
	r = r.WithContext(context.WithValue(r.Context(), TenantIDKey, "550e8400-e29b-41d4-a716-446655440001"))
	if TenantVerifiedFromRequest(r) {
		t.Fatal("anonymous tenant hint must NOT read as verified")
	}
	if id, ok := TenantIDFromRequest(r); !ok || id != "550e8400-e29b-41d4-a716-446655440001" {
		t.Fatal("hint must remain readable for pre-auth MFA flows")
	}
	// verified path: signature-checked JWT / API key set the flag
	r2 := httptest.NewRequest(http.MethodGet, "/api/v1/org/teams", nil)
	r2 = r2.WithContext(context.WithValue(context.WithValue(r2.Context(), TenantVerifiedKey, true), TenantIDKey, "550e8400-e29b-41d4-a716-446655440001"))
	if !TenantVerifiedFromRequest(r2) {
		t.Fatal("verified request must read true")
	}
	// absence (older callers / direct构造) reads false
	if TenantVerifiedFromRequest(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("no flag must default false")
	}
}
