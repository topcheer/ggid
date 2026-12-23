package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (R280) RFC 6749 §2.3.1 client_secret_basic through the gateway: a confidential
// client sends `Authorization: Basic base64(id:secret)` to the token endpoint.
// JWTAuth on a public path used to treat every non-Bearer Authorization header as
// a forged token and delete it, so the oauth service saw no credentials and no
// form client_id, could not resolve the tenant, and answered "missing or invalid
// tenant context" - the discovery document advertises the method. Found when the
// burrow admin console (first confidential client) exchanged its first code.

func jwtAuthPublicProbe(t *testing.T, path, authorization string) (reached bool, forwarded string) {
	t.Helper()
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	})
	handler := JWTAuth(nil, false, "", "")(next)
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Authorization", authorization)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code == http.StatusOK, seen
}

func TestJWTAuth_ClientBasicAuthPassesThrough_OnOAuthClientAuthEndpoints(t *testing.T) {
	// What a client sends: Basic base64("gcid_x:secret").
	const basic = "Basic Z2NpZF94OnNlY3JldA=="
	for _, path := range []string{"/oauth/token", "/oauth/revoke", "/oauth/introspect"} {
		reached, forwarded := jwtAuthPublicProbe(t, path, basic)
		if !reached {
			t.Fatalf("%s: request with client Basic auth never reached the backend", path)
		}
		if forwarded != basic {
			t.Fatalf("%s: client Basic auth must reach the oauth service verbatim, got %q", path, forwarded)
		}
	}
}

func TestJWTAuth_ClientBasicAuthStillStripped_OnOtherPublicPaths(t *testing.T) {
	// The old behaviour is kept everywhere else: a non-Bearer Authorization on a
	// public path is dropped before the backend sees it.
	reached, forwarded := jwtAuthPublicProbe(t, "/api/v1/auth/verify", "Basic Z2NpZF94OnNlY3JldA==")
	if !reached {
		t.Fatal("request on a public path must still reach the backend")
	}
	if forwarded != "" {
		t.Fatalf("non-Bearer Authorization on a non-OAuth public path must be stripped, got %q", forwarded)
	}
}

func TestJWTAuth_ForgedBearerStillStripped_OnTokenEndpoint(t *testing.T) {
	// The R226 rule is untouched on the same endpoint: a Bearer that fails
	// validation never reaches the backend, client-auth pass-through or not.
	reached, forwarded := jwtAuthPublicProbe(t, "/oauth/token", "Bearer not.a.jwt")
	if !reached {
		t.Fatal("request on a public path must still reach the backend")
	}
	if forwarded != "" {
		t.Fatalf("forged Bearer on /oauth/token must be stripped, got %q", forwarded)
	}
}

func TestIsOAuthClientAuthEndpoint(t *testing.T) {
	for _, p := range []string{"/oauth/token", "/oauth/revoke", "/oauth/introspect"} {
		if !isOAuthClientAuthEndpoint(p) {
			t.Errorf("%s: want client-auth endpoint", p)
		}
	}
	for _, p := range []string{"", "/", "/oauth", "/oauth/", "/oauth/authorize", "/oauth/jwks", "/oauth/token/", "/oauth/tokens", "/api/v1/oauth/clients", "/oauth/introspectx"} {
		if isOAuthClientAuthEndpoint(p) {
			t.Errorf("%q: must not be a client-auth endpoint (exact match only)", p)
		}
	}
}
