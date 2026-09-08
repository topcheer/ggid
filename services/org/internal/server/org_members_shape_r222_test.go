package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#430 R222) malformed org segments in .../members paths are 404s, not
// silent uuid.Nil member queries.
func TestOrgMembers_MalformedOrgSegment404(t *testing.T) {
	mux := http.NewServeMux()
	(&HTTPServer{}).RegisterRoutes(mux)

	for _, path := range []string{
		"/api/v1/organizations/not-a-uuid/members",
		"/api/v1/organizations/whatever/extra/members",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s: got %d want 404 (#430)", path, rr.Code)
		}
	}
}
