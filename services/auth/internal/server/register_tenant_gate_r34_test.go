package server

// (#599 R34) register's tenant is client-controllable (gateway anonymous
// header promotion or body fallback); users.tenant_id has no FK. The gate:
// tenant must exist + be active (SELECT EXISTS ... FROM tenants), and
// verification-unavailable fails CLOSED (503), never registers into an
// unverified tenant. DB-positive arms run under the docker-PG replay lane;
// these pins cover the fail-closed arms reachable without a pool.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func TestRegister_TenantGateFailClosed(t *testing.T) {
	h := New(nil) // nil authSvc AND nil pool
	h.registerRoutes()

	body := []byte(`{"email":"u@example.com","password":"Passw0rd!123","username":"user1","tenant_id":"550e8400-e29b-41d4-a716-446655440001"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewReader(body))
	// simulate the gateway-promoted tenant (context carries the hint)
	ctx := ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.MustParse("550e8400-e29b-41d4-a716-446655440001"), IsolationLevel: ggidtenant.IsolationShared})
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil pool must fail CLOSED with 503 before any INSERT, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestRegister_TenantGateNoTenantStillBlocked(t *testing.T) {
	h := New(nil)
	h.registerRoutes()
	// no tenant anywhere: previously 400 missing_tenant_context - unchanged
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewReader([]byte(`{"email":"u@example.com","password":"Passw0rd!123","username":"user1"}`)))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing tenant stays 400, got %d", rr.Code)
	}
}
