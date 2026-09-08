package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#414 R214) preference writes require owner-or-admin: the path userID
// previously let any caller rewrite another user's preferences on
// direct-to-identity access (bare mux trusts X-User-ID).
func TestUserPreferencesOwnerGate(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	caller := uuid.New()

	// Non-owner non-admin PUT -> 403.
	req := httptest.NewRequest(http.MethodPut,
		"/api/v1/users/"+target.String()+"/preferences",
		strings.NewReader(`{"locale":"en"}`))
	req.Header.Set("X-User-ID", caller.String())
	rr := httptest.NewRecorder()
	h.handleUserPreferences(context.Background(), target, rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT: got %d want 403 (#414)", rr.Code)
	}

	// Owner PUT passes the gate (nil map is handled downstream).
	req = httptest.NewRequest(http.MethodPut,
		"/api/v1/users/"+target.String()+"/preferences",
		strings.NewReader(`{"locale":"en"}`))
	req.Header.Set("X-User-ID", target.String())
	rr = httptest.NewRecorder()
	h.handleUserPreferences(context.Background(), target, rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("owner PUT must pass the gate (#414)")
	}

	// Admin PUT passes the gate without matching the owner.
	req = httptest.NewRequest(http.MethodPut,
		"/api/v1/users/"+target.String()+"/preferences",
		strings.NewReader(`{"locale":"en"}`))
	req.Header.Set("X-User-ID", caller.String())
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleUserPreferences(context.Background(), target, rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("admin PUT must pass the gate (#414)")
	}

	// GET stays readable (low-sensitivity defaults).
	req = httptest.NewRequest(http.MethodGet,
		"/api/v1/users/"+target.String()+"/preferences", nil)
	rr = httptest.NewRecorder()
	h.handleUserPreferences(context.Background(), target, rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("GET must stay readable (#414)")
	}
}
