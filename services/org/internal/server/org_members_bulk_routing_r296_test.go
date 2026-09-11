package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// (#511 R296) members/bulk and members/bulk-remove are ACTION sub-paths,
// not member IDs. The generic members/{userId} dispatch used to swallow
// them first (treating "bulk" as a member key -> 404), shadowing the bulk
// handlers into dead code on BOTH twin prefixes. Discriminator: GET on a
// bulk path must hit the bulk handler's method guard (405), not the
// member-by-ID UUID parse (404). Real org UUID so dispatch reaches the
// sub-path split; empty HTTPServer is fine because the method guard fires
// before any store or admin check.
func TestOrgMembersBulkRouting_R296(t *testing.T) {
	mux := http.NewServeMux()
	(&HTTPServer{}).RegisterRoutes(mux)

	orgID := uuid.New()
	for _, path := range []string{
		"/api/v1/orgs/" + orgID.String() + "/members/bulk",
		"/api/v1/organizations/" + orgID.String() + "/members/bulk",
		"/api/v1/orgs/" + orgID.String() + "/members/bulk-remove",
		"/api/v1/organizations/" + orgID.String() + "/members/bulk-remove",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: got %d want 405 (routed to the bulk handler's method guard, not members/{id}) (#511 R296)", path, rr.Code)
		}
	}
}
