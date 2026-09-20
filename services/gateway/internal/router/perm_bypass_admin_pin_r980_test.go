package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// (#980 R66) pin: a fine-grained permission (users:read) must NOT open an
// admin endpoint. checkRouteScope used to carry a dead "permission-key
// bypass" whose condition (!IsAdminEndpoint inside a block entered only
// when IsAdminEndpoint) could never fire; removing it must not change the
// observable contract - admin paths stay behind admin scope regardless of
// the caller's permission keys (the single-source gate is RequireAdminScope,
// middleware rbac.go).
func permPinRequest(t *testing.T, path string, perms []string) *httptest.ResponseRecorder {
	t.Helper()
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	claims := middleware.JWTCClaims{Subject: "u1", Permissions: perms}
	req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), claims))
	rec := httptest.NewRecorder()
	gw.checkRouteScope(rec, req)
	return rec
}

func TestCheckRouteScope_FineGrainedPermNoAdminBypass_R980(t *testing.T) {
	for _, tc := range []struct {
		name  string
		perms []string
	}{
		{"users read", []string{"users:read"}},
		{"users admin verb", []string{"users:admin"}},
		{"no permissions", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := permPinRequest(t, "/api/v1/users", tc.perms)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("admin endpoint must 403 for a non-admin caller regardless of permissions, got %d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "admin access required") {
				t.Fatalf("expected 'admin access required' envelope, got %s", rec.Body.String())
			}
		})
	}
}
