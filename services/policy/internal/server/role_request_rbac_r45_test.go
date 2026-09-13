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
