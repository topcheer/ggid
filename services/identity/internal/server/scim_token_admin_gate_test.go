package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#192 R75) the SCIM token LIST must not be enumerable by any authenticated
// tenant user: the admin guard used to be method-conditional (POST/PUT/DELETE
// only) while GET returned the tenant's full token inventory unauthenticated
// by RBAC (read/write authz asymmetry).
func TestSCIMTokenList_RequiresAdminScope(t *testing.T) {
	h := &HTTPHandler{scimRepo: &scimTokenRepo{}} // nil pool ok: guard must fire before any query

	cases := []struct {
		name   string
		method string
		scopes string
		want   int
	}{
		{"GET without admin scope", http.MethodGet, "openid,profile", http.StatusForbidden},
		{"GET with tenant:admin", http.MethodGet, "openid,tenant:admin", http.StatusAccepted}, // passes the gate (503/200 from list path, never 403)
		{"POST without admin scope", http.MethodPost, "openid,profile", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/v1/identity/scim/tokens", nil)
			tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
			req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
			req.Header.Set("X-Scopes", tc.scopes)
			req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
			w := httptest.NewRecorder()
			h.handleSCIMTokens(w, req)
			if tc.want == http.StatusForbidden && w.Code != http.StatusForbidden {
				t.Fatalf("expected 403, got %d (body: %s)", w.Code, w.Body.String())
			}
			if tc.want != http.StatusForbidden && w.Code == http.StatusForbidden {
				t.Fatalf("admin scope must pass the gate, got 403 (body: %s)", w.Body.String())
			}
		})
	}
}

// (#898 R33) the alias arm's gateway attestation is the relay HMAC +
// re-derived X-Scopes — NOT the never-injected X-Internal-Secret. The
// console/SDK JWT route (sdk useScimGroups) must pass without any
// internal-secret header; forged/non-admin contexts must 401.
func TestSCIMAliasJWTAdminContext_NoInternalSecretHeader(t *testing.T) {
	h := &HTTPHandler{} // scimRepo nil: the alias arm must not touch it
	cases := []struct {
		name    string
		path    string
		auth    string
		tenant  string
		scopes  string
		want    int
		reached bool
	}{
		{"alias admin JWT passes", "/api/v1/scim/Groups", "Bearer eyJ.payload.sig", "11111111-1111-1111-1111-111111111111", "openid,tenant:admin", http.StatusOK, true},
		{"alias non-admin JWT 401", "/api/v1/scim/Groups", "Bearer eyJ.payload.sig", "11111111-1111-1111-1111-111111111111", "openid,profile", http.StatusUnauthorized, false},
		{"alias no tenant 401", "/api/v1/scim/Groups", "Bearer eyJ.payload.sig", "", "openid,tenant:admin", http.StatusUnauthorized, false},
		{"canonical /scim/v2 JWT still requires SCIM token", "/scim/v2/Groups", "Bearer eyJ.payload.sig", "11111111-1111-1111-1111-111111111111", "openid,tenant:admin", http.StatusUnauthorized, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reached bool
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Authorization", tc.auth)
			if tc.tenant != "" {
				req.Header.Set("X-Tenant-ID", tc.tenant)
			}
			req.Header.Set("X-Scopes", tc.scopes)
			w := httptest.NewRecorder()
			h.scimTokenAuth(next).ServeHTTP(w, req)
			if reached != tc.reached {
				t.Fatalf("next reached = %v, want %v (status %d)", reached, tc.reached, w.Code)
			}
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// (#462 R257) bare "admin" scope is no longer admin-granting (dead vocab:
// no issuance path produces it; rbac.go:318 documents it unacceptable).
func TestSCIMToken_BareAdminScopeRejected(t *testing.T) {
	h := &HTTPHandler{scimRepo: &scimTokenRepo{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/scim/tokens", nil)
	tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
	req.Header.Set("X-Scopes", "openid,admin")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	h.handleSCIMTokens(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("bare admin scope must 403, got %d (body: %s)", w.Code, w.Body.String())
	}
}
