package httpserver

// (#88 R39) Regression: delegated-admin creation must require an admin
// scope (mirroring handleDelegate), derive the delegator from X-User-ID
// instead of the body, and cap expiry_hours at 720.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func delegatedAdminReq88(method, body string, hdrs map[string]string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/policies/delegated-admin", strings.NewReader(body))
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	return req
}

func TestDelegatedAdmin_RequiresAdminScopeAndCallerDelegator(t *testing.T) {
	s := &HTTPServer{}

	// No scope: 403 (old code had no check at all).
	req := delegatedAdminReq88(http.MethodPost, `{}`, nil)
	rr := httptest.NewRecorder()
	s.handleDelegatedAdmin(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no scopes: got %d want 403 (#88)", rr.Code)
	}

	// Ordinary scopes: 403.
	req = delegatedAdminReq88(http.MethodPost, `{}`, map[string]string{"X-Scopes": "users:read"})
	rr = httptest.NewRecorder()
	s.handleDelegatedAdmin(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("ordinary scopes: got %d want 403 (#88)", rr.Code)
	}

	// Admin scope but no X-User-ID: 401 (delegator cannot be established).
	req = delegatedAdminReq88(http.MethodPost, `{}`, map[string]string{"X-Scopes": "tenant:admin"})
	rr = httptest.NewRecorder()
	s.handleDelegatedAdmin(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("admin without X-User-ID: got %d want 401 (#88)", rr.Code)
	}
}

func TestDelegatedAdmin_ExpiryCappedAndDelegatorFromCaller(t *testing.T) {
	s := &HTTPServer{}
	hdrs := map[string]string{
		"X-Scopes":  "tenant:admin",
		"X-User-ID": "22222222-2222-2222-2222-222222222222",
		"X-Tenant-": "11111111-1111-1111-1111-111111111111",
	}

	// 100-year expiry rejected.
	req := delegatedAdminReq88(http.MethodPost,
		`{"delegate":"33333333-3333-3333-3333-333333333333","scope_type":"org","expiry_hours":876000}`, hdrs)
	rr := httptest.NewRecorder()
	s.handleDelegatedAdmin(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("876000h expiry: got %d want 400 (#88)", rr.Code)
	}

	// Valid request: delegator comes from the CALLER header, not the body
	// (which tries to spoof a platform-admin delegator). policyMap is nil so
	// Store is skipped; the 201 response echoes the persisted struct.
	req = delegatedAdminReq88(http.MethodPost,
		`{"delegator":"99999999-9999-9999-9999-999999999999","delegate":"33333333-3333-3333-3333-333333333333","scope_type":"org","expiry_hours":24}`, hdrs)
	rr = httptest.NewRecorder()
	s.handleDelegatedAdmin(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("valid delegated-admin: got %d want 201: %s (#88)", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "99999999-9999-9999-9999-999999999999") {
		t.Fatal("body delegator spoof honored - must derive from X-User-ID (#88)")
	}
	if !strings.Contains(rr.Body.String(), "22222222-2222-2222-2222-222222222222") {
		t.Fatal("caller not recorded as delegator (#88)")
	}
}
