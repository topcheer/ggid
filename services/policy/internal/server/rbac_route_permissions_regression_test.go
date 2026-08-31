package httpserver

// (#118 R49) Regression: route-permission PUTs are honestly rejected -
// system roles are frozen, custom roles are not enforced by the gateway
// (rbac_dynamic.go loads only system roles), so no write may silently
// pretend to grant access.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoleRoutePermissionsPUT_NeverSilentSuccess(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/roles/11111111-1111-1111-1111-111111111111/permissions",
		strings.NewReader(`{"permissions":[{"route_prefix":"/api/v1/users","permission_level":"read"}]}`))
	w := httptest.NewRecorder()
	s.handleRoleRoutePermissions(w, req)
	if w.Code == http.StatusOK {
		t.Fatalf("route-permission write must not silently succeed without an enforcing gateway (#118)")
	}
}
