package server

// (#104/#105/#106 R45) Regression: JIT mapping family admin-gated +
// validated; journey CRUD is tenant-scoped (repo predicate + handler
// enforcement); DID registry mutation/listing admin-only.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJourneyHandlers_TenantContextRequired(t *testing.T) {
	h := &HTTPHandler{}

	// No tenant context -> 403 on every record path (#105).
	for _, tc := range []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request, string)
	}{
		{"get", h.journeyGet},
		{"delete", h.journeyDelete},
	} {
		rr := httptest.NewRecorder()
		tc.fn(rr, httptest.NewRequest(http.MethodGet, "/api/v1/identity/journeys/x", nil), "some-id")
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s without tenant: got %d want 403 (#105)", tc.name, rr.Code)
		}
	}

	rr := httptest.NewRecorder()
	h.journeyUpdate(rr, httptest.NewRequest(http.MethodPut, "/api/v1/identity/journeys/x",
		strings.NewReader(`{"name":"n"}`)), "some-id")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("update without tenant: got %d want 403 (#105)", rr.Code)
	}
}

func TestDIDRegistry_AdminGate(t *testing.T) {
	h := &HTTPHandler{}

	// Register without admin scope -> 403 (#106).
	rr := httptest.NewRecorder()
	h.handleDIDRoute(rr, httptest.NewRequest(http.MethodPost, "/api/v1/identity/did/did:example:1", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("register without scope: got %d want 403 (#106)", rr.Code)
	}

	// Deactivate without admin scope -> 403 (#106).
	rr = httptest.NewRecorder()
	h.handleDIDRoute(rr, httptest.NewRequest(http.MethodDelete, "/api/v1/identity/did/did:example:1", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("deactivate without scope: got %d want 403 (#106)", rr.Code)
	}
}
