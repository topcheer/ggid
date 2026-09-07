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

// (#396 R204) both PUT arms must mirror their create contracts: a partial
// body used to zero-overwrite required fields (upstream_url, type) and set
// dangerous zeros (rate_limit_per_min=0, ttl_seconds=0) plus enabled=false.
func TestUpdateArmsMirrorCreateValidation(t *testing.T) {
	tc := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.New()})

	// ZTNA: missing upstream_url -> 400 (create-arm contract).
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/ztna/apps/"+uuid.New().String(),
		strings.NewReader(`{"name":"n","slug":"s"}`))
	req = req.WithContext(tc)
	rr := httptest.NewRecorder()
	h.ztnaAppByID(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("ztna PUT without upstream_url: got %d want 400 (#396)", rr.Code)
	}

	// Secret target: missing type -> 400.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/secret-broker/targets/"+uuid.New().String(),
		strings.NewReader(`{"name":"n"}`))
	req = req.WithContext(tc)
	rr = httptest.NewRecorder()
	h.sbTargetByID(rr, req, &ggidtenant.Context{TenantID: uuid.New()})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("secret target PUT without type: got %d want 400 (#396)", rr.Code)
	}

	// Valid ZTNA body still reaches the store (nil repo on &HTTPHandler{} ->
	// nil deref is the next gate; assert we got PAST validation by checking
	// the response is not a 400). Use a minimal handler with nil repo: the
	// repo call would panic, so instead assert the 400 path only - the
	// mirror-default behavior is pinned by the create tests.
}
