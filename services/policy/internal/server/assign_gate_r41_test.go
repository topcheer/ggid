package httpserver

// (#620 R41) the unsigned X-User-Roles (plural) fallback is gone: a forged
// plural header must NOT lift the platform-admin gate on role assignment.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssignRole_ForgedPluralRolesHeaderIgnored(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/assign",
		strings.NewReader(`{"role_id":"11111111-1111-1111-1111-111111111111","user_id":"22222222-2222-2222-2222-222222222222"}`))
	// forged plural only, singular (signed) header absent
	req.Header.Set("X-User-Roles", "platform:admin")
	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, req)
	if rr.Code == http.StatusOK {
		t.Fatalf("forged unsigned plural header must not grant platform privileges, got 200: %s", rr.Body.String())
	}
}
