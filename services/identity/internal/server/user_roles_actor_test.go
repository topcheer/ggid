package server

// (#79 R36) Regression: role grant actor handling - missing/unparseable
// X-User-ID must fail closed (400) instead of degrading to uuid.Nil, and
// self-assignment must 403. These run without a pool because input
// validation now precedes the database availability check.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func newUserRoleTestRequest(t *testing.T, method, target, actor string, targetUser uuid.UUID, body string) (*http.Request, *httptest.ResponseRecorder) {
	t.Helper()
	tid := uuid.New()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
	if actor != "" {
		req.Header.Set("X-User-ID", actor)
	}
	return req, httptest.NewRecorder()
}

func TestUserRoles_GrantMissingActorFailsClosed(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	req, w := newUserRoleTestRequest(t, http.MethodPost, "/api/v1/users/"+target.String()+"/roles", "", target, `{"role_id":"`+uuid.New().String()+`"}`)
	h.handleUserRoles(context.Background(), target, w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing X-User-ID (fail-closed actor), got %d body=%s", w.Code, w.Body.String())
	}
}

func TestUserRoles_GrantGarbageActorFailsClosed(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	req, w := newUserRoleTestRequest(t, http.MethodPost, "/api/v1/users/"+target.String()+"/roles", "not-a-uuid", target, `{"role_id":"`+uuid.New().String()+`"}`)
	h.handleUserRoles(context.Background(), target, w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unparseable X-User-ID, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestUserRoles_GrantSelfAssignmentForbidden(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	req, w := newUserRoleTestRequest(t, http.MethodPost, "/api/v1/users/"+target.String()+"/roles", target.String(), target, `{"role_id":"`+uuid.New().String()+`"}`)
	h.handleUserRoles(context.Background(), target, w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 self-assignment, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestUserRoles_GrantValidActorReachesDBGate(t *testing.T) {
	// Valid distinct actor + nil pool: input validation passes, request
	// proceeds to the database availability gate (503) - proving the actor
	// block no longer swallows valid requests.
	h := &HTTPHandler{}
	target := uuid.New()
	req, w := newUserRoleTestRequest(t, http.MethodPost, "/api/v1/users/"+target.String()+"/roles", uuid.New().String(), target, `{"role_id":"`+uuid.New().String()+`"}`)
	req.Header.Set("X-Scopes", "tenant:admin") // (#418 R216) grant now requires admin scope
	h.handleUserRoles(context.Background(), target, w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 (pool gate) for valid actor, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestUserRoles_TenantContextRequired(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+target.String()+"/roles", nil)
	w := httptest.NewRecorder()
	h.handleUserRoles(context.Background(), target, w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without tenant context, got %d", w.Code)
	}
}
