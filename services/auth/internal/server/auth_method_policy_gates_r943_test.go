package server

// (#943 R53) auth-method-policy mutation gate nail: handleAuthMethodPolicies'
// only gate used to be tenant context - ANY tenant member could
// POST/PUT/DELETE tenant-wide auth-hardening policy (forbid webauthn/totp
// for an arbitrary group). Mutation gate mirrors the family canon
// (conditional_access/admin_config/cae: mutation gated, GET tenant read open).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func r943Req(method, target, body string, scopes string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("X-Scopes", scopes)
	req = req.WithContext(tenant.WithContext(req.Context(), &tenant.Context{
		TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
	}))
	return req
}

func TestAuthMethodPolicies_MutationGate_R943(t *testing.T) {
	h := &Handler{}

	// Leg 1: ordinary tenant member -> every mutation 403 (the old contract
	// served 201/200/204).
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		h.handleAuthMethodPolicies(w, r943Req(m, "/api/v1/auth/method-policies", `{"group_id":"g1","forbidden_methods":["webauthn"]}`, "users:read"))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s with ordinary scope must 403, got %d body=%s", m, w.Code, w.Body.String())
		}
	}

	// Leg 2: no scopes at all -> 403 (fail-closed).
	w := httptest.NewRecorder()
	h.handleAuthMethodPolicies(w, r943Req(http.MethodPost, "/api/v1/auth/method-policies", `{}`, ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope POST must 403, got %d", w.Code)
	}

	// Leg 3: GET stays tenant-scoped open (repo nil -> 200 empty list, not 403).
	w = httptest.NewRecorder()
	h.handleAuthMethodPolicies(w, r943Req(http.MethodGet, "/api/v1/auth/method-policies", "", "users:read"))
	if w.Code != http.StatusOK {
		t.Fatalf("GET with ordinary scope must stay 200 (tenant read), got %d", w.Code)
	}

	// Leg 4: tenant:admin passes the gate and reaches validation - a
	// malformed PUT id proves the gate is not a skip (400 from the id parse,
	// not 403 from nowhere).
	w = httptest.NewRecorder()
	h.handleAuthMethodPolicies(w, r943Req(http.MethodPut, "/api/v1/auth/method-policies/not-a-uuid", `{"group_id":"g1"}`, "tenant:admin"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("admin PUT with malformed id must 400 at the parse leg, got %d", w.Code)
	}
}
