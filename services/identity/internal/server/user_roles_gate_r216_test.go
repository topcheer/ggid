package server

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// (#418 R216) role grant/revoke require an admin scope on the bare mux
// (direct-to-identity shape); GET list stays readable.
func TestUserRoles_AdminGate(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	actor := uuid.New()

	// Non-admin POST assign -> 403 (before any pool work).
	req, rr := newUserRoleTestRequest(t, http.MethodPost,
		"/api/v1/users/"+target.String()+"/roles", actor.String(), target,
		`{"role_id":"`+uuid.New().String()+`"}`)
	h.handleUserRoles(req.Context(), target, rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin assign: got %d want 403 (#418)", rr.Code)
	}

	// Non-admin DELETE revoke -> 403.
	req, rr = newUserRoleTestRequest(t, http.MethodDelete,
		"/api/v1/users/"+target.String()+"/roles/"+uuid.New().String(), actor.String(), target, "")
	h.handleUserRoles(req.Context(), target, rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin revoke: got %d want 403 (#418)", rr.Code)
	}

	// Admin POST passes the gate (nil pool -> 503/4xx downstream, NOT the
	// gate 403 - proves the gate does not swallow valid requests).
	req, rr = newUserRoleTestRequest(t, http.MethodPost,
		"/api/v1/users/"+target.String()+"/roles", actor.String(), target,
		`{"role_id":"`+uuid.New().String()+`"}`)
	req.Header.Set("X-Scopes", "tenant:admin")
	h.handleUserRoles(req.Context(), target, rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("admin assign must pass the gate, got 403: %s (#418)", rr.Body.String())
	}

	// GET list without scopes stays readable (nil pool -> honest empty).
	req, rr = newUserRoleTestRequest(t, http.MethodGet,
		"/api/v1/users/"+target.String()+"/roles", actor.String(), target, "")
	h.handleUserRoles(req.Context(), target, rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("GET list must stay readable, got 403 (#418)")
	}
}
