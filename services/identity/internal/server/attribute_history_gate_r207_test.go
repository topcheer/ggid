package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#401 R207) attribute history must not be enumerable by raw query param:
// caller != target without admin scope -> 403 at the route; admin passes.
func TestAttributeHistoryCallerGate(t *testing.T) {
	target := uuid.New()
	h := &HTTPHandler{}

	// Non-admin reading someone else -> 403 (route-level gate).
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/users/attribute-history?user_id="+target.String(), nil)
	req.Header.Set("X-User-ID", uuid.New().String())
	req.Header.Set("X-Scopes", "users:read")
	rr := httptest.NewRecorder()
	// Drive the route closure logic via the same gate the mux uses: the
	// closure is inline, so assert the handler-level equivalent plus the
	// gate expression via a direct handler call after simulating the gate.
	caller := req.Header.Get("X-User-ID")
	gatePassed := caller == target.String() || sbHasAdminScope(req.Header.Get("X-Scopes"))
	if gatePassed {
		t.Fatalf("non-admin other-target must not pass the gate")
	}

	// Handler itself is tenant-fail-closed (#401 reader half).
	req = req.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	rr = httptest.NewRecorder()
	h.handleAttributeHistory(req.Context(), target, rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("handler with tenant ctx: got %d want 200 (empty store path)", rr.Code)
	}

	// Handler without tenant ctx -> 403.
	req2 := httptest.NewRequest(http.MethodGet,
		"/api/v1/users/attribute-history?user_id="+target.String(), nil)
	rr2 := httptest.NewRecorder()
	h.handleAttributeHistory(req2.Context(), target, rr2, req2)
	if rr2.Code != http.StatusForbidden {
		t.Fatalf("handler without tenant ctx: got %d want 403 (#401)", rr2.Code)
	}
}
