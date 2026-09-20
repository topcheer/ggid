package server

// (#959 R59) Regression pin: handleTenantSuspendActivate and tenantCreate had
// zero in-service authorization - the gateway platform-only prefix was the
// only guard, so direct connects could suspend/activate any tenant and mint
// tenants with a self-assigned enterprise plan. Mirrors tenantDelete (R227)
// and the org twin (tenant_action_handler.go) canon.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r959Req(method, target, body, scopes string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	return req
}

func TestTenantSuspendActivate_PlatformGate(t *testing.T) {
	h := &HTTPHandler{}
	const path = "/api/v1/tenants/acme/suspend"

	// No scopes -> 403 (previously ran the UPDATE unchecked).
	w := httptest.NewRecorder()
	h.handleTenantSuspendActivate(w, r959Req(http.MethodPost, path, "", ""), "acme", "suspend")
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope suspend: got %d, want 403", w.Code)
	}

	// tenant:admin is NOT enough - tenant lifecycle is a platform action.
	w = httptest.NewRecorder()
	h.handleTenantSuspendActivate(w, r959Req(http.MethodPost, path, "", "tenant:admin"), "acme", "suspend")
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant-admin suspend: got %d, want 403", w.Code)
	}

	// platform:admin passes the gate and reaches the default-tenant guard
	// (proves ordering without needing a DB pool).
	w = httptest.NewRecorder()
	h.handleTenantSuspendActivate(w, r959Req(http.MethodPost, path, "", "platform:admin"), "default", "suspend")
	if w.Code != http.StatusForbidden {
		t.Fatalf("platform default suspend: got %d, want 403 (default guard)", w.Code)
	}
	if !strings.Contains(w.Body.String(), "default tenant") {
		t.Fatalf("expected default-tenant guard message, got: %s", w.Body.String())
	}
}

func TestTenantCreate_PlatformGate(t *testing.T) {
	h := &HTTPHandler{}
	const body = `{"name":"acme","plan":"enterprise"}`

	// No scopes -> 403 (previously created the tenant unchecked).
	w := httptest.NewRecorder()
	h.tenantCreate(w, r959Req(http.MethodPost, "/api/v1/tenants", body, ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope create: got %d, want 403", w.Code)
	}

	// tenant:admin is not enough for tenant creation.
	w = httptest.NewRecorder()
	h.tenantCreate(w, r959Req(http.MethodPost, "/api/v1/tenants", body, "tenant:admin"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant-admin create: got %d, want 403", w.Code)
	}

	// platform:admin passes the gate and reaches body validation (bad
	// plan -> 400), proving the gate does not swallow valid flows.
	w = httptest.NewRecorder()
	h.tenantCreate(w, r959Req(http.MethodPost, "/api/v1/tenants", `{"name":"acme","plan":"cosmic"}`, "platform:admin"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("platform bad-plan create: got %d, want 400 (validation reached)", w.Code)
	}
}
