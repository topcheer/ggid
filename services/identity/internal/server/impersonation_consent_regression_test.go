package server

// (#87 R39) Regression: impersonation consent grant/revoke must be
// admin-gated, require a bounded expiry (max 24h, no never-expiring consent),
// and validate granted_to (UUID or the platform_admin enum). All cases below
// fail before any DB access, so a zero-value handler suffices.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func consentReq87(method, tenant, body string, hdrs map[string]string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/tenants/"+tenant+"/consents", strings.NewReader(body))
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	return req
}

func TestConsentGrant_RequiresTenantAdminScope(t *testing.T) {
	h := &HTTPHandler{}
	tenant := "11111111-1111-1111-1111-111111111111"

	cases := []struct {
		name string
		hdrs map[string]string
	}{
		{"same-tenant ordinary member (old bug: allowed)", map[string]string{
			"X-Tenant-ID": tenant, "X-User-ID": "22222222-2222-2222-2222-222222222222"}},
		{"different-tenant tenant:admin", map[string]string{
			"X-Tenant-ID": "33333333-3333-3333-3333-333333333333", "X-Scopes": "tenant:admin"}},
		{"no headers at all", map[string]string{}},
	}
	for _, tc := range cases {
		req := consentReq87(http.MethodPost, tenant, `{}`, tc.hdrs)
		rr := httptest.NewRecorder()
		h.consentGrant(rr, req, tenant)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d want 403 (#87)", tc.name, rr.Code)
		}
	}

	// Same-tenant admin passes the authz gate (fails later on body/expiry
	// validation with 400, NOT 403 - proving the admin gate opened).
	req := consentReq87(http.MethodPost, tenant, `{}`, map[string]string{
		"X-Tenant-ID": tenant,
		"X-Scopes":    "tenant:admin",
		"X-User-ID":   "22222222-2222-2222-2222-222222222222",
	})
	rr := httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code == http.StatusForbidden {
		t.Fatal("same-tenant tenant:admin blocked at the authz gate (#87)")
	}

	// Platform admin on another tenant also passes the gate.
	req = consentReq87(http.MethodPost, tenant, `{}`, map[string]string{
		"X-Tenant-ID": "33333333-3333-3333-3333-333333333333",
		"X-Scopes":    "platform:admin",
		"X-User-ID":   "22222222-2222-2222-2222-222222222222",
	})
	rr = httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code == http.StatusForbidden {
		t.Fatal("platform:admin blocked at the authz gate (#87)")
	}
}

func TestConsentGrant_ExpiryBounded(t *testing.T) {
	h := &HTTPHandler{}
	tenant := "11111111-1111-1111-1111-111111111111"
	admin := map[string]string{
		"X-Tenant-ID": tenant,
		"X-Scopes":    "tenant:admin",
		"X-User-ID":   "22222222-2222-2222-2222-222222222222",
	}
	user := "22222222-2222-2222-2222-222222222222"

	// Missing expiry: 400 (used to mean never-expiring).
	req := consentReq87(http.MethodPost, tenant,
		`{"granted_to":"`+user+`","scope":"full"}`, admin)
	rr := httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing expires_at: got %d want 400 (#87)", rr.Code)
	}

	// Far future (permanent in practice): 400.
	far := time.Now().UTC().Add(200 * 365 * 24 * time.Hour).Format(time.RFC3339)
	req = consentReq87(http.MethodPost, tenant,
		`{"granted_to":"`+user+`","scope":"full","expires_at":"`+far+`"}`, admin)
	rr = httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("far-future expires_at: got %d want 400 (#87)", rr.Code)
	}

	// Past expiry: 400.
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	req = consentReq87(http.MethodPost, tenant,
		`{"granted_to":"`+user+`","scope":"full","expires_at":"`+past+`"}`, admin)
	rr = httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("past expires_at: got %d want 400 (#87)", rr.Code)
	}

	// Valid 1h expiry passes validation - without a DB pool the handler may
	// panic or 500 at the persistence layer, so guard with recover and
	// assert only that no VALIDATION rejection (400) was produced.
	soon := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	req = consentReq87(http.MethodPost, tenant,
		`{"granted_to":"`+user+`","scope":"full","expires_at":"`+soon+`"}`, admin)
	rr = httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }()
		h.consentGrant(rr, req, tenant)
	}()
	if rr.Code == http.StatusBadRequest {
		t.Fatalf("valid 1h consent rejected by validation: %s (#87)", rr.Body.String())
	}
}

func TestConsentGrant_GrantedToAndReasonValidation(t *testing.T) {
	h := &HTTPHandler{}
	tenant := "11111111-1111-1111-1111-111111111111"
	admin := map[string]string{
		"X-Tenant-ID": tenant,
		"X-Scopes":    "tenant:admin",
		"X-User-ID":   "22222222-2222-2222-2222-222222222222",
	}
	soon := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)

	// Free-text granted_to: 400.
	req := consentReq87(http.MethodPost, tenant,
		`{"granted_to":"support-team-distribution-list","expires_at":"`+soon+`"}`, admin)
	rr := httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("free-text granted_to: got %d want 400 (#87)", rr.Code)
	}

	// Oversized reason: 400.
	req = consentReq87(http.MethodPost, tenant,
		`{"granted_to":"platform_admin","expires_at":"`+soon+`","reason":"`+strings.Repeat("x", 600)+`"}`, admin)
	rr = httptest.NewRecorder()
	h.consentGrant(rr, req, tenant)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("600-char reason: got %d want 400 (#87)", rr.Code)
	}
}

func TestConsentRevoke_RequiresAdminAndTenantMatch(t *testing.T) {
	h := &HTTPHandler{}
	tenant := "11111111-1111-1111-1111-111111111111"

	// No headers: 403 (old code went straight to the UPDATE).
	req := consentReq87(http.MethodDelete, tenant, "", map[string]string{})
	rr := httptest.NewRecorder()
	h.consentRevoke(rr, req, tenant, "99999999-9999-9999-9999-999999999999")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("anonymous revoke: got %d want 403 (#87)", rr.Code)
	}

	// Same-tenant ordinary member: 403.
	req = consentReq87(http.MethodDelete, tenant, "", map[string]string{"X-Tenant-ID": tenant})
	rr = httptest.NewRecorder()
	h.consentRevoke(rr, req, tenant, "99999999-9999-9999-9999-999999999999")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin revoke: got %d want 403 (#87)", rr.Code)
	}
}
