package middleware

// (#142 R58) regression: the audit usage ingest/query routes relied on
// the gateway being the only ingress - InternalAuthPathOnly only guards
// /internal/ paths. InternalAuthPaths must enforce the full HMAC on the
// explicit list and pass everything else through.

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestInternalAuthPaths_SignedPasses_UnsignedRejected(t *testing.T) {
	cfg := InternalAuthConfig{
		Secret:       []byte("test-secret"),
		ReplayWindow: int64((5 * time.Minute).Seconds()),
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := InternalAuthPaths(cfg, "/api/v1/audit/usage")(inner)

	// Unsigned request to a protected path -> denied.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/usage", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned protected path: expected 403 (deny() semantics), got %d", rec.Code)
	}

	// Signed request -> passes.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/usage", nil)
	SignInternalRequest(req, "gateway-metering", []byte("test-secret"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed protected path: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Unprotected path passes without signature.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/events", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unprotected path: expected 200, got %d", rec.Code)
	}
}

func TestInternalAuthPaths_NoSecret_NoOp(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := InternalAuthPaths(InternalAuthConfig{}, "/api/v1/audit/usage")(inner)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/usage", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("no-secret dev mode must be a no-op, got %d", rec.Code)
	}
}
