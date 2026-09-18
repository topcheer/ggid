package middleware

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok":true}`))
	})
}

// boundSig mirrors the identity-bound gateway-metering signature (#337 R149):
// no identity headers on these synthetic requests -> empty binding parts.
func boundSig(t *testing.T, secret []byte, tsStr, reqID string) string {
	t.Helper()
	payload := relayPayload("gateway-metering", tsStr, reqID, "GET", "/api/v1/users", "", "", "", "", "", "")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestInternalAuth_ValidSignature(t *testing.T) {
	secret := []byte("test-secret")
	cfg := InternalAuthConfig{Secret: secret}
	ts := time.Now().Unix()
	reqID := "req-123"
	sig := boundSig(t, secret, strconv.FormatInt(ts, 10), reqID)

	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set(InternalAuthHeaderService, "gateway-metering")
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(InternalAuthHeaderSignature, sig)
	req.Header.Set("X-Request-ID", reqID)

	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestInternalAuth_MissingHeaders(t *testing.T) {
	cfg := InternalAuthConfig{Secret: []byte("s")}
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("expected 403, got %d", w.Code)
	}
}

func TestInternalAuth_ExpiredTimestamp(t *testing.T) {
	secret := []byte("test-secret")
	cfg := InternalAuthConfig{Secret: secret, ReplayWindow: 120}
	oldTs := time.Now().Unix() - 300 // 5 min ago
	sig := boundSig(t, secret, strconv.FormatInt(oldTs, 10), "req-1")

	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set(InternalAuthHeaderService, "gateway-metering")
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(oldTs, 10))
	req.Header.Set(InternalAuthHeaderSignature, sig)

	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("expected 403 for expired timestamp, got %d", w.Code)
	}
}

func TestInternalAuth_WrongSignature(t *testing.T) {
	cfg := InternalAuthConfig{Secret: []byte("correct")}
	ts := time.Now().Unix()
	// Generate a valid signature with a DIFFERENT secret.
	wrongSig := boundSig(t, []byte("wrong-secret"), strconv.FormatInt(ts, 10), "")

	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set(InternalAuthHeaderService, "gateway-metering")
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(InternalAuthHeaderSignature, wrongSig)

	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("expected 403 for wrong signature, got %d", w.Code)
	}
}

func TestInternalAuth_Whitelist(t *testing.T) {
	cfg := InternalAuthConfig{
		Secret:    []byte("s"),
		Whitelist: []string{"/healthz", "/metrics"},
	}

	for _, path := range []string{"/healthz", "/metrics"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("whitelisted %s should be 200, got %d", path, w.Code)
		}
	}

	// (#888 R29) E2E negative: entries without trailing slash are EXACT
	// matches only - prefix siblings must stay HMAC-gated (403 for missing
	// signature), the same rule identity's header-strip layer now consumes
	// via WhitelistMatch.
	for _, path := range []string{"/healthz-status", "/metrics-export", "/health"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
		if w.Code != 403 {
			t.Errorf("non-whitelisted prefix sibling %s must be 403, got %d", path, w.Code)
		}
	}
}

func TestInternalAuth_PrevSecret(t *testing.T) {
	current := []byte("new-secret")
	prev := []byte("old-secret")
	cfg := InternalAuthConfig{Secret: current, PrevSecret: prev}
	ts := time.Now().Unix()
	// Sign with old secret.
	sig := boundSig(t, prev, strconv.FormatInt(ts, 10), "r1")

	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set(InternalAuthHeaderService, "gateway-metering")
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(InternalAuthHeaderSignature, sig)
	req.Header.Set("X-Request-ID", "r1")

	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("prev secret should be accepted during rotation, got %d", w.Code)
	}
}

func TestInternalAuth_NilSecretAllows(t *testing.T) {
	cfg := InternalAuthConfig{Secret: nil}
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	w := httptest.NewRecorder()
	InternalAuth(cfg)(testHandler()).ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("nil secret should allow all (dev mode), got %d", w.Code)
	}
}

func TestSignInternalRequest(t *testing.T) {
	secret := []byte("test-secret")
	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set("X-Request-ID", "req-99")
	SignInternalRequest(req, "gateway-metering", secret)

	if req.Header.Get(InternalAuthHeaderService) != "gateway-metering" {
		t.Error("service header not set")
	}
	if req.Header.Get(InternalAuthHeaderTimestamp) == "" {
		t.Error("timestamp header not set")
	}
	if req.Header.Get(InternalAuthHeaderSignature) == "" {
		t.Error("signature header not set")
	}

	// Verify the signature is valid.
	ts := req.Header.Get(InternalAuthHeaderTimestamp)
	sig := req.Header.Get(InternalAuthHeaderSignature)
	expected := relayPayload("gateway-metering", ts, "req-99", "GET", "/api/v1/users",
		req.Header.Get("X-User-ID"), req.Header.Get("X-Tenant-ID"),
		req.Header.Get("X-Scopes"), req.Header.Get("X-User-Role"),
		req.Header.Get("X-Is-Admin"), req.Header.Get("X-User-Scopes"))
	expectedMAC := hmac.New(sha256.New, secret)
	expectedMAC.Write([]byte(expected))
	expected = hex.EncodeToString(expectedMAC.Sum(nil))
	if sig != expected {
		t.Error("signature mismatch")
	}
}

// (#170 R68) Regression: the "gateway" service identity is reserved for the
// (removed) relay signing and must be rejected on ingress - the gateway
// Director used to sign every proxied client request with it, letting relayed
// tenant traffic pass InternalAuth gates (audit's billing ingest).
func TestInternalAuth_GatewayIdentityRejected(t *testing.T) {
	secret := []byte("test-secret")
	cfg := InternalAuthConfig{Secret: secret}
	ts := time.Now().Unix()
	reqID := "req-170"
	sig := ComputeSignatureBound(secret, "gateway", strconv.FormatInt(ts, 10), reqID, "GET", "/api/v1/users")

	req := httptest.NewRequest("GET", "/api/v1/users", nil)
	req.Header.Set(InternalAuthHeaderService, "gateway")
	req.Header.Set(InternalAuthHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(InternalAuthHeaderSignature, sig)
	req.Header.Set("X-Request-ID", reqID)

	h := InternalAuth(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("reserved gateway identity must be denied even with a valid signature, got %d: %s", rec.Code, rec.Body.String())
	}
}

// (#545 R314) the empty-secret fail-open branches now WARN once per process
// instead of passing through silently. Pin both halves: the warning fires
// (visible misconfig diagnostics) and warn-once really means once.
func TestInternalAuth_EmptySecretWarnsOnce(t *testing.T) {
	// Reset the process-wide once: earlier tests in this package (e.g.
	// NilSecretAllows) legitimately trip the same warn path and would have
	// consumed it already.
	warnEmptyInternalAuthSecretOnce = sync.Once{}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	warnEmptyInternalAuthSecret("test-site-A")
	warnEmptyInternalAuthSecret("test-site-B")
	warnEmptyInternalAuthSecret("test-site-A")

	out := buf.String()
	if !strings.Contains(out, "test-site-A") || !strings.Contains(out, "WITHOUT internal auth") {
		t.Fatalf("expected a visible WARNING for the empty-secret site, got %q (#545 R314)", out)
	}
	if strings.Count(out, "WARNING") != 1 {
		t.Fatalf("warn-once violated: %d warnings logged (#545 R314)", strings.Count(out, "WARNING"))
	}
}
