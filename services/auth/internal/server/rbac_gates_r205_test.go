package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#397 R205) campaign CRUD is an admin configuration surface: any tenant
// member with a valid JWT used to write the shared store rendered in other
// tenants' consoles. Non-admin scope -> 403; admin -> past the gate.
func TestEnrollmentCampaignsAdminGate(t *testing.T) {
	h := &Handler{}

	// Non-admin scope rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/enrollment/campaigns",
		strings.NewReader(`{"name":"c","method":"email"}`))
	req.Header.Set("X-Scopes", "users:read")
	rr := httptest.NewRecorder()
	h.handleEnrollmentCampaigns(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("campaign POST without admin scope: got %d want 403 (#397)", rr.Code)
	}

	// (#458 R248) the shared global store is platform-only now:
	// tenant:admin 403, platform:admin passes (in-memory append path).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/enrollment/campaigns",
		strings.NewReader(`{"name":"c","method":"email"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	rr = httptest.NewRecorder()
	h.handleEnrollmentCampaigns(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("campaign POST with admin scope: got %d want 201 (#397)", rr.Code)
	}
}

// (#398 R205) the destructive arms must require a management-grade scope:
// api-keys:read alone (mintable via the create-arm whitelist) used to pass
// the insensitive HasPrefix gate and could rotate/revoke every tenant key.
func TestAPIKeyRotateRevokeActionSensitiveGate(t *testing.T) {
	// Reach the rotate arm's gate via the routed handler with a dead pool
	// (mirror api_key_rotate_test.go): X-Scopes carries only the read scope.
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/api-keys/"+uuid.New().String()+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:read")
	rr := httptest.NewRecorder()

	h := &Handler{pool: apiKeyDeadPool(t)}
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	h.handleAPIKeys(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("rotate with api-keys:read only: got %d want 403 (#398)", rr.Code)
	}
}
