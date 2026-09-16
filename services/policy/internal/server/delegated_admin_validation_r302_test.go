package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#520 R302) delegated_admin is the unmigrated half of the delegation
// array cap (#494 R282): permissions <= 100, per-element non-empty.
func delegatedAdminReq302(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/delegated-admin", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	return req
}

func TestDelegatedAdmin_PermissionsValidated_R302(t *testing.T) {
	s := &HTTPServer{}

	perms := make([]string, 101)
	for i := range perms {
		perms[i] = "users:read"
	}
	manyJSON := `["` + strings.Join(perms, `","`) + `]`

	for _, tc := range []struct {
		name string
		body string
		want int
	}{{
		name: "over 100 permissions",
		body: `{"delegate":"u1","scope_type":"tenant","permissions":` + manyJSON + `}`, want: http.StatusBadRequest,
	}, {
		name: "empty permission",
		body: `{"delegate":"u1","scope_type":"tenant","permissions":[""]}`, want: http.StatusBadRequest,
	}, {
		name: "valid",
		// (#546 A2 R35) registry keys are three-part resource:action:scope;
		// the old placeholder "users:read" predates registry validation and
		// would now be rejected as unknown.
		body: `{"delegate":"u1","scope_type":"tenant","permissions":["users:read:tenant"]}`, want: http.StatusCreated,
	}, {
		name: "unknown permission key rejected (#546 A2)",
		body: `{"delegate":"u1","scope_type":"tenant","permissions":["platform:*"]}`, want: http.StatusBadRequest,
	}, {
		name: "mixed unknown among valid (#546 A2)",
		body: `{"delegate":"u1","scope_type":"tenant","permissions":["users:read:tenant","made:up:key"]}`, want: http.StatusBadRequest,
	}} {
		rr := httptest.NewRecorder()
		s.handleDelegatedAdmin(rr, delegatedAdminReq302(tc.body))
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d body=%s (#520 R302)", tc.name, rr.Code, tc.want, rr.Body.String())
		}
	}
}
