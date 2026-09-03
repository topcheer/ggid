package server

// (#247 R99) regression: ALL password-policy writes are admin-gated. The
// #158 instance-scope fix left the tenant-scope path open - any tenant user
// could rewrite their own tenant's policy to the minimum.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPasswordPolicyConfig_PutNoAdminScopeRejected(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/providers/password-policy",
		strings.NewReader(`{"scope":"tenant","tenant_id":"11111111-1111-1111-1111-111111111111","policy":{"min_length":1}}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111") // own tenant: the #247 hole
	w := httptest.NewRecorder()
	h.handlePasswordPolicyConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#247 tenant-scope PUT without admin scope must be 403, got %d", w.Code)
	}
}
