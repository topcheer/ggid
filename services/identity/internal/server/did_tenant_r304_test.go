package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#524 R304) DID register/deactivate must thread the caller tenant into
// the policy-map store: the old bare Delete removed the row in ANY tenant,
// and the old plain Store left tenant_id NULL so a tenant-scoped delete
// could never match. Handlers under test run with a nil-pool repo (store
// no-ops) - the assertions guard the tenant-context contract itself.
func TestDIDRegistry_TenantContextRequired_R304(t *testing.T) {
	h := &HTTPHandler{identityPolicyMap: &identityPolicyMapRepo{}}

	// Deactivate without tenant context: must 400, not silently proceed
	// with a tenant-less cross-tenant delete.
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/did/did%3Aweb%3Aa.example.com", nil)
	rr := httptest.NewRecorder()
	h.handleDIDDeactivate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("deactivate without tenant ctx: got %d want 400 (#524 R304)", rr.Code)
	}

	// Register without tenant context: must 400, not store a NULL-tenant row.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/identity/did", strings.NewReader(`{"did":"did:web:b.example.com"}`))
	rr = httptest.NewRecorder()
	h.handleDIDRegister(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("register without tenant ctx: got %d want 400 (#524 R304)", rr.Code)
	}
}

func TestDIDRegistry_WithTenantContextSucceeds_R304(t *testing.T) {
	h := &HTTPHandler{identityPolicyMap: &identityPolicyMapRepo{}}
	tc := ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/did", strings.NewReader(`{"did":"did:web:c.example.com"}`)).WithContext(tc)
	rr := httptest.NewRecorder()
	h.handleDIDRegister(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("register with tenant ctx: got %d want 201 (#524 R304)", rr.Code)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/v1/identity/did/did%3Aweb%3Ac.example.com", nil).WithContext(tc)
	rr = httptest.NewRecorder()
	h.handleDIDDeactivate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("deactivate with tenant ctx: got %d want 200 (#524 R304)", rr.Code)
	}
}
