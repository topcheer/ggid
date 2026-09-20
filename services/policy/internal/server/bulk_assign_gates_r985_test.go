package httpserver

// (#985 R68) handleBulkAssign used to miss EVERY gate the single-assign
// path has: no instance-role hierarchy check, no SoD evaluation, no
// target-user tenant validation. These pins nail the three mirrors.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

func bulk985Req(t uuid.UUID, roleID uuid.UUID, userIDs ...uuid.UUID) *http.Request {
	ids := make([]string, len(userIDs))
	for i, u := range userIDs {
		ids[i] = u.String()
	}
	body, _ := json.Marshal(map[string][]string{"user_ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/"+roleID.String()+"/bulk-assign", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-Role", "tenant:admin")    // NOT platform admin
	req.Header.Set("X-User-ID", uuid.New().String()) // never a target
	req.Header.Set("X-Tenant-ID", t.String())
	return req
}

// Leg 3 (hierarchy, defense-in-depth): a per-tenant seeded platform:admin
// role row must not be bulk-assignable by a tenant admin.
func TestBulkAssign_InstanceRoleKey403_R985(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "platform:admin", TenantID: tenant}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant admin must not bulk-assign a platform:admin role row, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no user_roles write may happen, got %d", ur.assigns)
	}
}

// Leg 3 (hierarchy): Nil-tenant SystemRole with a custom (non-denylist) Key.
func TestBulkAssign_NilTenantSystemRole403_R985(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:wide", SystemRole: true}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("Nil-tenant SystemRole must 403 even with custom Key, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no user_roles write may happen, got %d", ur.assigns)
	}
}

// Leg 2 (SoD): assigning "admin" to a user already holding "auditor"
// (default rule conflict) must land in the per-item error envelope, not a
// silent write.
func TestBulkAssign_SoDBlocked_R985(t *testing.T) {
	tenant := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "admin", TenantID: tenant}
	s, ur := new575Server(role, true)

	orig := sodLoadCurrentRoles
	sodLoadCurrentRoles = func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error) {
		return []string{"auditor"}, nil
	}
	t.Cleanup(func() { sodLoadCurrentRoles = orig })

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusOK {
		t.Fatalf("SoD-blocked item is per-item in the envelope, got %d: %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Assigned int              `json:"assigned"`
		Errors   []map[string]any `json:"error_details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Assigned != 0 || len(body.Errors) != 1 {
		t.Fatalf("expected assigned=0 errors=1, got assigned=%d errors=%d: %s", body.Assigned, len(body.Errors), rr.Body.String())
	}
	if !strings.Contains(body.Errors[0]["error"].(string), "SoD violation") {
		t.Fatalf("expected SoD violation error, got %v", body.Errors[0])
	}
	if ur.assigns != 0 {
		t.Fatalf("SoD-blocked assignment must not write, got %d", ur.assigns)
	}
}

// Leg 2 (SoD fail-closed): a lookup failure must reject the WHOLE batch
// with 503 (#586 canon), never partial-assign around an unchecked control.
func TestBulkAssign_SoDUnavailable503_R985(t *testing.T) {
	tenant := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	orig := sodLoadCurrentRoles
	sodLoadCurrentRoles = func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error) {
		return nil, context.DeadlineExceeded
	}
	t.Cleanup(func() { sodLoadCurrentRoles = orig })

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("SoD lookup failure must fail the whole batch closed (503), got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no write may happen on SoD unavailability, got %d", ur.assigns)
	}
}

// Leg 1 (target-tenant, #575 F2 sibling): a user outside the caller tenant
// must land in the per-item error envelope, not a cross-tenant write.
func TestBulkAssign_ForeignTenantUserRejected_R985(t *testing.T) {
	tenant := uuid.MustParse("44444444-4444-4444-4444-444444444444")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, false) // user lives in another tenant

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusOK {
		t.Fatalf("foreign-user item is per-item in the envelope, got %d: %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Assigned int              `json:"assigned"`
		Errors   []map[string]any `json:"error_details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Assigned != 0 || len(body.Errors) != 1 {
		t.Fatalf("expected assigned=0 errors=1, got assigned=%d errors=%d: %s", body.Assigned, len(body.Errors), rr.Body.String())
	}
	if !strings.Contains(body.Errors[0]["error"].(string), "not found in caller tenant") {
		t.Fatalf("expected tenant-validation error, got %v", body.Errors[0])
	}
	if ur.assigns != 0 {
		t.Fatalf("cross-tenant bulk write must not happen, got %d", ur.assigns)
	}
}

// Clean leg: a tenant-scoped custom role for an in-tenant user still lands.
func TestBulkAssign_CleanLegStillAssigns_R985(t *testing.T) {
	tenant := uuid.MustParse("55555555-5555-5555-5555-555555555555")
	roleID, uid := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, bulk985Req(tenant, roleID, uid), roleID)
	if rr.Code != http.StatusOK {
		t.Fatalf("clean bulk assign must stay assignable, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 1 {
		t.Fatalf("expected exactly one assign, got %d", ur.assigns)
	}
}
