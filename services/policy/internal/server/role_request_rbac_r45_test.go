package httpserver

// (#630 R45) role-request RBAC quad pins: list tenant predicate, approve
// admin gate, verified reviewer identity, tenant ownership on mutation.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func seedReq630(id, tenant string) {
	roleRequestStore.Lock()
	roleRequestStore.requests[id] = &roleRequest{
		ID: id, UserID: "u-" + id, RoleID: "r-" + id, TenantID: tenant,
		Status: "pending",
	}
	roleRequestStore.Unlock()
}

func TestRoleRequest_ListTenantPredicate(t *testing.T) {
	seedReq630("rr-a-630", "11111111-1111-1111-1111-111111111111")
	seedReq630("rr-b-630", "22222222-2222-2222-2222-222222222222")
	defer func() {
		roleRequestStore.Lock()
		delete(roleRequestStore.requests, "rr-a-630")
		delete(roleRequestStore.requests, "rr-b-630")
		roleRequestStore.Unlock()
	}()

	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies/role-requests", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.listRoleRequests(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list must 200, got %d", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(body, "rr-b-630") {
		t.Fatal("foreign-tenant request must be invisible (#630)")
	}
	if !strings.Contains(body, "rr-a-630") {
		t.Fatal("own-tenant request must be visible")
	}
}

func TestRoleRequest_ApproveGatedAndVerified(t *testing.T) {
	seedReq630("rr-c-630", "11111111-1111-1111-1111-111111111111")
	defer func() {
		roleRequestStore.Lock()
		delete(roleRequestStore.requests, "rr-c-630")
		roleRequestStore.Unlock()
	}()

	s := &HTTPServer{}
	// No admin scope: 403 (was: any authenticated user could approve).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-requests/rr-c-630/approve",
		strings.NewReader(`{"approver_id":"attacker"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.approveRoleRequest(rr, req, "rr-c-630")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("approve without admin scope must 403, got %d", rr.Code)
	}

	// Admin scope but foreign tenant: 404 (invisible, not 403 - no leak).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-requests/rr-c-630/approve",
		strings.NewReader(`{"comment":"ok"}`))
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "admin-222")
	rr = httptest.NewRecorder()
	s.approveRoleRequest(rr, req, "rr-c-630")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("foreign-tenant approve must 404, got %d", rr.Code)
	}

	// Own tenant + admin scope + verified user: approved, ReviewedBy is the
	// verified header identity, never the (now-ignored) body self-report.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-requests/rr-c-630/approve",
		strings.NewReader(`{"approver_id":"attacker","comment":"ok"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "verified-admin")
	rr = httptest.NewRecorder()
	s.approveRoleRequest(rr, req, "rr-c-630")
	if rr.Code != http.StatusOK {
		t.Fatalf("own-tenant admin approve must 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "verified-admin") {
		t.Fatal("ReviewedBy must be the verified X-User-ID, not the body self-report")
	}
	if strings.Contains(rr.Body.String(), "attacker") {
		t.Fatal("body approver_id must never reach the governance record")
	}
}

func TestRoleRequest_StoreBounded(t *testing.T) {
	// (#631 R45) terminal records older than 30 days are swept on insert.
	roleRequestStore.Lock()
	roleRequestStore.requests["rr-old-631"] = &roleRequest{
		ID: "rr-old-631", TenantID: "t", Status: "approved",
		ReviewedAt: "2020-01-01T00:00:00Z",
	}
	n := len(roleRequestStore.requests)
	roleRequestStore.Unlock()
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-requests",
		strings.NewReader(`{"user_id":"33333333-3333-3333-3333-333333333333","role_id":"r1","tenant_id":"44444444-4444-4444-4444-444444444444","reason":"x"}`))
	rr := httptest.NewRecorder()
	s.createRoleRequest(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create must 201, got %d: %s", rr.Code, rr.Body.String())
	}
	roleRequestStore.RLock()
	_, oldGone := roleRequestStore.requests["rr-old-631"]
	after := len(roleRequestStore.requests)
	roleRequestStore.RUnlock()
	if oldGone {
		t.Fatal("stale terminal record must be swept on insert (#631)")
	}
	if after > n+1 {
		t.Fatalf("store must not grow net after sweep: before=%d after=%d", n, after)
	}
	// cleanup
	roleRequestStore.Lock()
	for id := range roleRequestStore.requests {
		delete(roleRequestStore.requests, id)
	}
	roleRequestStore.Unlock()
}
