package httpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/service"
)


// (#815 R44) the dynamic-roles / auto-assign / campaigns trio ran with zero
// gates on the bare mux - POST wrote global grant rules and cross-tenant
// campaign rows, GET dumped them all. All three must 403 without an admin
// scope now (same canon as role_template/#630 siblings).
func TestPolicyStores_AdminGate_R815(t *testing.T) {
	s := NewHTTPServer(nil, service.NewPolicyService(nil), nil)
	cases := []struct {
		method, path string
	}{
		{http.MethodPost, "/api/v1/policies/dynamic-roles"},
		{http.MethodGet, "/api/v1/policies/dynamic-roles"},
		{http.MethodPost, "/api/v1/policies/access-reviews/auto-assign"},
		{http.MethodGet, "/api/v1/policy/auto-assignment/campaigns"},
	}
	for _, c := range cases {
		var body io.Reader
		if c.method == http.MethodPost {
			body = strings.NewReader(`{}`)
		}
		req := httptest.NewRequest(c.method, c.path, body)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: expected 403 without admin scope, got %d", c.method, c.path, rec.Code)
		}
	}
}
