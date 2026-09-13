package server

// (#623 R42) scope management mutations must be admin-gated; unauthenticated
// scope-tampering returns 403.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScopeManagement_AdminGated(t *testing.T) {
	// POST deprecate without admin scope -> 403
	rr := httptest.NewRecorder()
	handleScopeDeprecation(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes/profile.read/deprecate", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("deprecate without admin scope must 403, got %d", rr.Code)
	}
	// PUT description without admin scope -> 403
	rr = httptest.NewRecorder()
	handleScopeDescription(rr, httptest.NewRequest(http.MethodPut, "/api/v1/oauth/scopes/profile.read/description", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("description without admin scope must 403, got %d", rr.Code)
	}
}
