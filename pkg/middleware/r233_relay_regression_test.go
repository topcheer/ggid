package middleware

// (#233 R93) regressions: RelayAuthPathOnly must reject unsigned or wrongly-
// signed non-internal requests (the direct-port forged-header path), accept
// properly signed gateway-relay requests, pass whitelisted paths, and leave
// /internal/ to InternalAuth - which must REJECT the gateway-relay identity
// (reserved, #170 confused-deputy prevention in both directions).

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func r233Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func r233Mux() http.Handler {
	cfg := InternalAuthConfig{Secret: []byte("r93-test-secret")}
	return RelayAuthPathOnly(cfg)(InternalAuthPathOnly(cfg)(r233Handler()))
}

func r233Sign(req *http.Request, secret []byte) {
	ts := time.Now().Unix()
	req.Header.Set(InternalAuthHeaderService, RelayServiceName)
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(ts, 10))
	payload := relayPayload(RelayServiceName, strconv.FormatInt(ts, 10), req.Header.Get("X-Request-ID"), req.Method, req.URL.Path,
		req.Header.Get("X-User-ID"), req.Header.Get("X-Tenant-ID"))
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	req.Header.Set(InternalAuthHeaderSignature, hex.EncodeToString(mac.Sum(nil)))
}

func TestRelayAuth_RejectsUnsigned(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/delegate", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // forged, the #233 shape
	w := httptest.NewRecorder()
	r233Mux().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#233 unsigned relayed request must be 401, got %d", w.Code)
	}
}

func TestRelayAuth_AcceptsSigned(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/delegate", nil)
	r233Sign(req, []byte("r93-test-secret"))
	w := httptest.NewRecorder()
	r233Mux().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("#233 properly signed relayed request must pass, got %d", w.Code)
	}
}

func TestRelayAuth_WrongSecretRejected(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies/delegations", nil)
	r233Sign(req, []byte("attacker-secret"))
	w := httptest.NewRecorder()
	r233Mux().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#233 wrong-secret signature must be 401, got %d", w.Code)
	}
}

func TestRelayAuth_WhitelistPasses(t *testing.T) {
	cfg := InternalAuthConfig{Secret: []byte("r93-test-secret"), Whitelist: []string{"/healthz"}}
	mux := RelayAuthPathOnly(cfg)(r233Handler())
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("#233 whitelisted /healthz must pass, got %d", w.Code)
	}
}

func TestInternalAuth_RejectsRelayIdentity(t *testing.T) {
	// A gateway-relay signature must NEVER open an /internal/ endpoint.
	req := httptest.NewRequest(http.MethodPost, "/internal/usage/ingest", nil)
	r233Sign(req, []byte("r93-test-secret"))
	w := httptest.NewRecorder()
	r233Mux().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#233/#170 gateway-relay identity on /internal/ must be rejected, got %d", w.Code)
	}
}
