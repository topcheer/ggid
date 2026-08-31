package server

// (#85 R38) Regression: the internal revoke-user HMAC must bind the request
// body (sha256 compared against X-Internal-Body-Hash), enforce a symmetric
// 120s timestamp window (future timestamps used to pass forever), and fail
// closed when the secret is unconfigured.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func signInternal85(path string, ts int64, body []byte, secret string) (sig, bodyHash string) {
	sum := sha256.Sum256(body)
	bodyHash = hex.EncodeToString(sum[:])
	message := "POST:" + path + ":" + strconv.FormatInt(ts, 10) + ":" + bodyHash
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil)), bodyHash
}

func internalReq85(t *testing.T, ts int64, body []byte, secret, overrideBodyHash string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/internal/revoke-user", bytes.NewReader(body))
	sig, bh := signInternal85("/api/v1/auth/internal/revoke-user", ts, body, secret)
	if overrideBodyHash != "" {
		bh = overrideBodyHash
	}
	req.Header.Set("X-Internal-Signature", sig)
	req.Header.Set("X-Internal-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Internal-Body-Hash", bh)
	return req
}

func TestVerifyInternalSignature_BindsBody(t *testing.T) {
	h := &Handler{internalSecret: "topsecret"}
	origBody := []byte(`{"tenant_id":"11111111-1111-1111-1111-111111111111","user_id":"22222222-2222-2222-2222-222222222222"}`)

	// Honest request verifies.
	req := internalReq85(t, time.Now().Unix(), origBody, "topsecret", "")
	if !h.verifyInternalSignature(req) {
		t.Fatal("correctly signed request rejected")
	}
	// Restored body must be decodable after verification.
	var decoded map[string]string
	if err := json.NewDecoder(req.Body).Decode(&decoded); err != nil {
		t.Fatalf("body not restored after verification: %v", err)
	}

	// Replay with a DIFFERENT body but the original (sig, ts, bodyHash) triple:
	// the attacker revokes another user. Must fail.
	evilBody := []byte(`{"tenant_id":"11111111-1111-1111-1111-111111111111","user_id":"33333333-3333-3333-3333-333333333333"}`)
	sig, bh := signInternal85("/api/v1/auth/internal/revoke-user", time.Now().Unix(), origBody, "topsecret")
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/internal/revoke-user", bytes.NewReader(evilBody))
	req.Header.Set("X-Internal-Signature", sig)
	req.Header.Set("X-Internal-Timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set("X-Internal-Body-Hash", bh)
	if h.verifyInternalSignature(req) {
		t.Fatal("signature accepted for a body it was not signed over - replay-with-swapped-body possible (#85)")
	}
}

func TestVerifyInternalSignature_SymmetricWindow(t *testing.T) {
	h := &Handler{internalSecret: "topsecret"}
	body := []byte(`{}`)

	// Stale (>120s old) rejected.
	if h.verifyInternalSignature(internalReq85(t, time.Now().Add(-5*time.Minute).Unix(), body, "topsecret", "")) {
		t.Error("stale timestamp accepted")
	}
	// FUTURE timestamp must now be rejected (used to pass forever).
	if h.verifyInternalSignature(internalReq85(t, time.Now().Add(5*time.Minute).Unix(), body, "topsecret", "")) {
		t.Error("future timestamp accepted (#85)")
	}
	// Slight skew inside the window is fine.
	if !h.verifyInternalSignature(internalReq85(t, time.Now().Add(-10*time.Second).Unix(), body, "topsecret", "")) {
		t.Error("in-window timestamp rejected")
	}
}

func TestVerifyInternalSignature_RequiresBodyHash(t *testing.T) {
	h := &Handler{internalSecret: "topsecret"}
	body := []byte(`{}`)
	req := internalReq85(t, time.Now().Unix(), body, "topsecret", "")
	req.Header.Set("X-Internal-Body-Hash", "") // strip the claim
	if h.verifyInternalSignature(req) {
		t.Error("missing body hash accepted (#85)")
	}
}

func TestInternalRevokeUser_FailClosedWithoutSecret(t *testing.T) {
	h := &Handler{} // unconfigured secret
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/internal/revoke-user", bytes.NewReader([]byte(`{}`)))
	rr := httptest.NewRecorder()
	h.handleInternalRevokeUser(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured secret must fail closed: got %d want 503 (#85)", rr.Code)
	}
}
