package middleware

// (R489 sa-73 #742) Platform-only gate reachability pin: the four
// platformOnlyPaths entries without a defaultAdminPrefixes twin
// (/api/v1/certificates, /oauth/jwks/rotate, /oauth/token-events/,
// /oauth/resource-allowed) previously skipped RequireAdminScope entirely at
// the IsAdminEndpoint early returns - the in-branch platform checks were
// dead rows on this leg. The hoisted gate must 403 tenant:admin (JWT and
// API-key legs) and pass platform:admin through to the next handler.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequireAdminScope_PlatformOnlyReachable_R489(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := RequireAdminScope(next)

	paths := []string{
		"/api/v1/certificates",
		"/api/v1/certificates/cert-1",
		"/api/v1/oauth/jwks/rotate",
		"/api/v1/oauth/token-events/x",
		"/api/v1/oauth/resource-allowed",
	}

	for _, p := range paths {
		// JWT leg: tenant:admin must be 403 (previously fell through the
		// non-admin early return - the gateway layer was absent).
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
			Subject: "user-1",
			Scopes:  []string{"tenant:admin"},
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("JWT tenant:admin %s: got %d want 403", p, w.Code)
		}

		// API-key leg: tenant:admin scopes in context (no JWT subject) must be 403.
		req = httptest.NewRequest(http.MethodGet, p, nil)
		req = req.WithContext(context.WithValue(req.Context(), APIKeyScopesKey, []string{"tenant:admin"}))
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("API-key tenant:admin %s: got %d want 403", p, w.Code)
		}

		// platform:admin JWT passes the gate.
		req = httptest.NewRequest(http.MethodGet, p, nil)
		req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
			Subject: "user-1",
			Scopes:  []string{"platform:admin"},
		}))
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("JWT platform:admin %s: got %d want 200", p, w.Code)
		}
	}

	// Control: an ordinary tenant path is untouched by the hoisted gate.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
		Subject: "user-1",
		Scopes:  []string{"profile"},
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("control tenant path: got %d want 200", w.Code)
	}
}
