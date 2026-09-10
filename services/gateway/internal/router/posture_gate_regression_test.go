package router

// (#466 R260) PUT /api/v1/devices/posture/policies/* was dispatched with only
// the handler's tenant-context check - any authenticated tenant user could
// rewrite the device compliance policy. The dispatch now requires admin scope
// (same stance as the R227 rate-limits gate). Claims injected via
// WithVerifiedClaims per the gateway test convention.
import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

func posturePutReq(t *testing.T, scopes []string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/devices/posture/policies/strict", nil)
	return req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{
		Subject: "user-123",
		Scopes:  scopes,
	}))
}

func TestPosturePolicyUpdate_RequiresAdminScope(t *testing.T) {
	gw := &Gateway{}
	// Non-admin authenticated user: the gate must 403 before anything else.
	req := posturePutReq(t, []string{"openid", "users:read"})
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin PUT posture policy: expected 403, got %d (body: %s)", w.Code, w.Body.String())
	}
	if !contains(w.Body.String(), "admin scope required") {
		t.Errorf("expected admin-scope message, got: %s", w.Body.String())
	}

	// Admin scope passes the gate (lands in the engine-nil 503 branch here -
	// the point is that the 403 admin gate is no longer the verdict).
	req = posturePutReq(t, []string{"openid", "tenant:admin"})
	w = httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatalf("admin PUT posture policy must pass the admin gate, got 403 (body: %s)", w.Body.String())
	}
}
