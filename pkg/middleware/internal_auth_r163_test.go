package middleware

// (#348/#349 R163) regressions: (a) the relay HMAC now binds the
// AUTHORIZATION headers too - a captured signed request replayed with
// X-Scopes swapped to platform:admin must fail verification (identity makes
// every admin-gate decision off X-Scopes, ~39 readers); (b) the relay gate
// accepts the deliberately permitted auth-service direct-caller identity
// (auth calls identity without transiting the gateway) while still
// rejecting unsigned callers.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func r163RelayChain() http.Handler {
	return RelayAuthPathOnly(InternalAuthConfig{
		Secret: []byte("test-secret"),
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
}

func r163SignedReq(t *testing.T, service, scopes string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/jit-config", nil)
	req.Header.Set("X-User-ID", "user-uuid")
	req.Header.Set("X-Tenant-ID", "tenant-uuid")
	req.Header.Set("X-Scopes", scopes)
	SignInternalRequest(req, service, []byte("test-secret"))
	return req
}

func TestRelayAuth_CapturedScopeSwapRejected(t *testing.T) {
	handler := r163RelayChain()

	// Sanity: the signed request with its original scopes passes.
	ok := r163SignedReq(t, RelayServiceName, "profile:read")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, ok)
	if rec.Code != http.StatusOK {
		t.Fatalf("properly signed relay request must pass, got %d", rec.Code)
	}

	// Capture-then-swap: same signature, X-Scopes escalated.
	tampered := r163SignedReq(t, RelayServiceName, "profile:read")
	tampered.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, tampered)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("scope-swapped replay must be rejected, got %d", rec.Code)
	}

	// Same for the admin boolean header.
	tampered2 := r163SignedReq(t, RelayServiceName, "profile:read")
	tampered2.Header.Set("X-Is-Admin", "true")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, tampered2)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("X-Is-Admin-injected replay must be rejected, got %d", rec.Code)
	}
}

func TestRelayAuth_AuthServiceIdentityAccepted(t *testing.T) {
	handler := r163RelayChain()

	// auth-service is a permitted direct caller with a valid HMAC.
	signed := r163SignedReq(t, "auth-service", "")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signed)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed auth-service request must pass, got %d", rec.Code)
	}

	// Unsigned caller is still rejected on non-whitelist routes.
	unsigned := httptest.NewRequest(http.MethodGet, "/api/v1/users/jit-config", nil)
	unsigned.Header.Set("X-Tenant-ID", "tenant-uuid")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, unsigned)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned request must be rejected, got %d", rec.Code)
	}

	// Unknown service identity with a valid HMAC is rejected too.
	rogue := r163SignedReq(t, "rogue-service", "")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, rogue)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unknown service identity must be rejected, got %d", rec.Code)
	}
}
