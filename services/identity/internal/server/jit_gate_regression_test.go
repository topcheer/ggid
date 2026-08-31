package server

// (#104 R45) Regression: the /jit/ route family requires an admin scope
// (previously no in-service authz at all - InternalAuthPathOnly only gates
// /internal/ paths), and mapping creation validates tenant context, the
// protocol enum, and role-ID formats (they flow verbatim into AssignedRoles).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func jitReq(method, body, scopes string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/identity/jit/mappings", strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	return req
}

func TestJITMapping_AdminScopeAndValidation(t *testing.T) {
	h := &HTTPHandler{}

	// Route family gate: no scope / ordinary user -> 403.
	for _, sc := range []string{"", "users:read"} {
		rr := httptest.NewRecorder()
		h.handleJIT(rr, jitReq(http.MethodGet, "", sc))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("GET scopes=%q: got %d want 403 (#104)", sc, rr.Code)
		}
	}
	// tenant:admin passes the family gate (GET list with no tenant ctx
	// returns empty rather than erroring).
	rr := httptest.NewRecorder()
	h.handleJIT(rr, jitReq(http.MethodGet, "", "tenant:admin"))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET tenant:admin: got %d want 200 (#104)", rr.Code)
	}

	// POST bodies below carry a tenant context (the tc==nil 403 fires
	// before body validation).
	withTenant := func(req *http.Request) *http.Request {
		tid, _ := uuid.Parse("11111111-1111-1111-1111-111111111111")
		return req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
	}

	// POST with admin scope but invalid protocol -> 400.
	rr = httptest.NewRecorder()
	h.handleJIT(rr, withTenant(jitReq(http.MethodPost,
		`{"protocol":"../../evil","idp_entity_id":"x"}`, "tenant:admin")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST bad protocol: got %d want 400 (#104)", rr.Code)
	}

	// POST with non-UUID group_map key -> 400.
	rr = httptest.NewRecorder()
	h.handleJIT(rr, withTenant(jitReq(http.MethodPost,
		`{"protocol":"saml","idp_entity_id":"x","group_map":{"role-superadmin-any":"grp"}}`, "tenant:admin")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST bad group_map key: got %d want 400 (#104)", rr.Code)
	}

	// POST with non-UUID default_role_id -> 400.
	rr = httptest.NewRecorder()
	h.handleJIT(rr, withTenant(jitReq(http.MethodPost,
		`{"protocol":"oidc","idp_entity_id":"x","default_role_id":"not-a-uuid"}`, "tenant:admin")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST bad default_role_id: got %d want 400 (#104)", rr.Code)
	}
}
