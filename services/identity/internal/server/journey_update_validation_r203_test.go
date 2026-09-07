package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#395 R203) the journeys PUT must mirror the create arm's validation:
// the update used to decode the whole JourneyDefinition with zero checks,
// so a partial body zero-overwrote description/definition and stored an
// empty status that the list filter could never match again.
func TestJourneyUpdateValidation(t *testing.T) {
	h := &HTTPHandler{}

	// Empty name -> 400 (create-arm contract).
	rr := httptest.NewRecorder()
	h.journeyUpdate(rr, httptest.NewRequest(http.MethodPut, "/api/v1/identity/journeys/x",
		strings.NewReader(`{"name":""}`)), "some-id")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("empty name: got %d want 400 (#395)", rr.Code)
	}

	// Out-of-vocabulary status -> 400 (enum drift pins the list filter).
	rr = httptest.NewRecorder()
	h.journeyUpdate(rr, httptest.NewRequest(http.MethodPut, "/api/v1/identity/journeys/x",
		strings.NewReader(`{"name":"n","status":"zombie"}`)), "some-id")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad status: got %d want 400 (#395)", rr.Code)
	}

	// Valid body still reaches the tenant gate (403 without context).
	rr = httptest.NewRecorder()
	h.journeyUpdate(rr, httptest.NewRequest(http.MethodPut, "/api/v1/identity/journeys/x",
		strings.NewReader(`{"name":"n"}`)), "some-id")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("valid body without tenant: got %d want 403 (#105 unchanged)", rr.Code)
	}
}
