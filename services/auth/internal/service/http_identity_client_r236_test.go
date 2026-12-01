package service

// (#448 R236 regression) identity gates POST /api/v1/users behind
// sbHasAdminScope(X-Scopes). CreateUserFromSocial used to send no X-Scopes,
// so every self-registration / LDAP / social JIT provisioning was rejected
// with 403 "admin scope required" while the auth client surfaced only
// "identity service returned 403" (users table stayed empty). The fix sends
// X-Scopes: tenant:admin on that one call; this test runs the request through
// the REAL RelayAuthPathOnly middleware (R163 HMAC gate) wrapped around a
// handler that mirrors the R236 admin gate, proving BOTH that the gate now
// passes and that the scope header is covered by the signature (the relay
// verifier recomputes the payload from the received X-Scopes).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggmw "github.com/ggid/ggid/pkg/middleware"
)

const r236TestSecret = "r236-test-internal-secret-0123456789abcdef"

// r236IdentityMux mirrors identity's production chain for /api/v1/users:
// RelayAuthPathOnly (signature gate, auth-service allowed) -> R236 admin gate.
func r236IdentityMux(t *testing.T, gotScopes *string) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		*gotScopes = r.Header.Get("X-Scopes")
		// R236 gate, verbatim semantics of identity's sbHasAdminScope.
		admin := false
		for _, sc := range strings.Split(*gotScopes, ",") {
			switch strings.ToLower(strings.TrimSpace(sc)) {
			case "platform:admin", "tenant:admin":
				admin = true
			}
		}
		if !admin {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"permission_denied","message":"admin scope required"}}`))
			return
		}
		var req map[string]string
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["username"] == "" || req["email"] == "" || req["password"] == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       "7c7e0f0a-1111-4222-8333-444455556666",
			"username": req["username"],
			"email":    req["email"],
			"status":   "active",
		})
	})
	return ggmw.RelayAuthPathOnly(ggmw.InternalAuthConfig{Secret: []byte(r236TestSecret)})(mux)
}

func TestCreateUserFromSocial_PassesIdentityAdminGateWithSignedScope(t *testing.T) {
	t.Setenv("GGID_ENV", "test")
	t.Setenv("GGID_INTERNAL_SECRET", r236TestSecret)

	var gotScopes, gotTenant string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenant = r.Header.Get("X-Tenant-ID")
		r236IdentityMux(t, &gotScopes).ServeHTTP(w, r)
	}))
	defer srv.Close()

	c := NewHTTPIdentityClient(srv.URL)
	tenantID := uuid.MustParse("d3b378c5-0d61-4b7c-bc54-02fe0da98606")

	u, err := c.CreateUserFromSocial(context.Background(), tenantID, "david", "david@example.com", "David", "ldap", "uid=david,ou=people,dc=example,dc=com", nil)
	if err != nil {
		t.Fatalf("CreateUserFromSocial must pass identity's R236 admin gate, got %v", err)
	}
	if u == nil || u.ID == uuid.Nil || u.Email != "david@example.com" {
		t.Fatalf("created user must be parsed from the identity response, got %+v", u)
	}
	if gotTenant != tenantID.String() {
		t.Fatalf("request must target the caller's tenant, got X-Tenant-ID=%q", gotTenant)
	}
	if gotScopes != "tenant:admin" {
		t.Fatalf("CreateUserFromSocial must assert tenant:admin (narrowest scope the R236 gate accepts), got X-Scopes=%q", gotScopes)
	}
}

func TestCreateUserFromSocial_WithoutScopeIsRejectedByR236Gate(t *testing.T) {
	// Control: proves the gate in the fixture is real, i.e. the test above
	// passes because of the scope header and not because the gate is a no-op.
	// Drive the mux directly with a signed request that lacks X-Scopes.
	req, _ := http.NewRequest("POST", "/api/v1/users", strings.NewReader(`{"username":"david","email":"d@example.com","password":"Xq-Lp-abc-1!Z"}`))
	req.Header.Set("X-Tenant-ID", "d3b378c5-0d61-4b7c-bc54-02fe0da98606")
	ggmw.SignInternalRequest(req, "auth-service", []byte(r236TestSecret))
	rec := httptest.NewRecorder()
	var got string
	r236IdentityMux(t, &got).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "admin scope required") {
		t.Fatalf("fixture must reject a scope-less signed request with the R236 403, got %d %s", rec.Code, rec.Body.String())
	}
}
