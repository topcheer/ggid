package httpserver

// (#214 R84) regressions: org structural/membership mutations require
// tenant:admin|platform:admin scope in-service - the gateway admin-gate axes
// cover none of the org/departments/teams prefixes, so before this fix any
// authenticated tenant member (incl. read-only Viewer) could delete org
// units, rewrite inheritance, and bulk-change membership.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func orgMux() *http.ServeMux {
	srv := newTestOrgServer()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	return mux
}

func doOrg(t *testing.T, method, path, body string, hdr map[string]string) int {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	orgMux().ServeHTTP(rr, req)
	return rr.Code
}

func TestOrgMutation_AdminScopeRequired(t *testing.T) {
	orgID := uuid.MustParse("550e8400-e29b-41d4-a716-446655440001")
	tenantHdr := map[string]string{"X-Tenant-ID": "550e8400-e29b-41d4-a716-446655440000"}
	adminHdr := map[string]string{
		"X-Tenant-ID": "550e8400-e29b-41d4-a716-446655440000", "X-Scopes": "tenant:admin"}

	cases := []struct {
		name      string
		method    string
		path      string
		body      string
		noScope   int // expected WITHOUT X-Scopes
		withAdmin int // expected WITH tenant:admin (must NOT be 403)
	}{
		{"org delete", http.MethodDelete, "/api/v1/orgs/" + orgID.String(), "", http.StatusForbidden, -1},
		{"org update", http.MethodPut, "/api/v1/orgs/" + orgID.String(), `{"name":"x"}`, http.StatusForbidden, -1},
		{"member invite", http.MethodPost, "/api/v1/orgs/" + orgID.String() + "/members", `{"user_id":"` + uuid.New().String() + `"}`, http.StatusForbidden, -1},
		{"member remove", http.MethodDelete, "/api/v1/orgs/" + orgID.String() + "/members/" + uuid.New().String(), "", http.StatusForbidden, -1},
		{"member import", http.MethodPost, "/api/v1/orgs/" + orgID.String() + "/members/import", `{"members":[]}`, http.StatusForbidden, -1},
		{"dept create", http.MethodPost, "/api/v1/departments", `{"org_id":"` + orgID.String() + `","name":"d"}`, http.StatusForbidden, -1},
		{"team create", http.MethodPost, "/api/v1/teams", `{"org_id":"` + orgID.String() + `","name":"t"}`, http.StatusForbidden, -1},
	}
	for _, tc := range cases {
		if got := doOrg(t, tc.method, tc.path, tc.body, tenantHdr); got != tc.noScope {
			t.Errorf("#214 %s without admin scope: got %d, want 403", tc.name, got)
		}
		if got := doOrg(t, tc.method, tc.path, tc.body, adminHdr); got == http.StatusForbidden {
			t.Errorf("#214 %s WITH tenant:admin scope: got 403 (gate must pass; downstream code %d acceptable)", tc.name, got)
		}
	}
}

func TestOrgInherit_AdminScopeRequired(t *testing.T) {
	orgID := uuid.MustParse("550e8400-e29b-41d4-a716-446655440001")
	parent := uuid.MustParse("550e8400-e29b-41d4-a716-446655440002")
	path := "/api/v1/orgs/" + orgID.String() + "/inherit/" + parent.String()

	tenantHdr := map[string]string{"X-Tenant-ID": "550e8400-e29b-41d4-a716-446655440000"}
	if got := doOrg(t, http.MethodPost, path, "", tenantHdr); got != http.StatusForbidden {
		t.Errorf("#214 inherit without admin scope: got %d, want 403", got)
	}
	adminHdr := map[string]string{
		"X-Tenant-ID": "550e8400-e29b-41d4-a716-446655440000", "X-Scopes": "platform:admin"}
	if got := doOrg(t, http.MethodPost, path, "", adminHdr); got == http.StatusForbidden {
		t.Errorf("#214 inherit WITH platform:admin scope: got 403 (gate must pass)")
	}
}
