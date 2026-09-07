package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#405 R209) jit provisioning is admin territory: gate fires after body
// decode but before tenant derivation; ctx replaces the raw header the R10
// comment never matched.
func TestJITProvisionGates(t *testing.T) {
	h := &HTTPHandler{}
	body := strings.NewReader(`{"provider":"ldap","external_id":"x","email":"a@b.c"}`)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/jit-provision", body)
	req.Header.Set("X-Tenant-ID", "spoofed")
	rr := httptest.NewRecorder()
	h.handleJITProvision(req.Context(), rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("jit provision without admin scope: got %d want 403 (#405)", rr.Code)
	}

	body2 := strings.NewReader(`{"provider":"ldap","external_id":"x","email":"a@b.c"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/users/jit-provision", body2)
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "spoofed")
	rr = httptest.NewRecorder()
	h.handleJITProvision(req.Context(), rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("jit admin without ctx (spoofed header must not help): got %d want 403 (#405)", rr.Code)
	}
}
