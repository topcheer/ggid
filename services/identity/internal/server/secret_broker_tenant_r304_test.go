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

// (#526 R304) sbTargets/sbTargetByID used a conditional tenant overwrite
// (`if tc != nil`), so a nil tenant context persisted the body tenant_id
// verbatim. Both arms must fail closed like the rest of the family canon
// (dlp/jit/rate_limit). With a tenant context the path proceeds normally
// (503 store-unreachable here proves the gate passed).
func TestSecretBroker_NilTenantFailsClosed_R304(t *testing.T) {
	h := &HTTPHandler{}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/secrets/targets",
		strings.NewReader(`{"name":"n","type":"env","ttl_seconds":60,"tenant_id":"22222222-2222-2222-2222-222222222222"}`))
	rr := httptest.NewRecorder()
	h.sbTargets(rr, req, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST nil tc: got %d want 403 (#526 R304)", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/secrets/targets/33333333-3333-3333-3333-333333333333",
		strings.NewReader(`{"name":"n","type":"env","ttl_seconds":60,"tenant_id":"22222222-2222-2222-2222-222222222222"}`))
	rr = httptest.NewRecorder()
	h.sbTargetByID(rr, req, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("PUT nil tc: got %d want 403 (#526 R304)", rr.Code)
	}

	tc := ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/secrets/targets",
		strings.NewReader(`{"name":"n","type":"env","ttl_seconds":60}`)).WithContext(tc)
	rr = httptest.NewRecorder()
	h.sbTargets(rr, req, &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
	if rr.Code == http.StatusForbidden {
		t.Fatalf("POST with tc: got 403 - gate must not block a valid tenant context (#526 R304)")
	}
}
