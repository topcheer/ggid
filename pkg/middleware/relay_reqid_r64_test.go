package middleware

// (R64 sa-129 P0 regression pin) The service assembly canon puts RequestID
// OUTERMOST, and RequestID now propagates a minted id inward via the request
// header (nesting idempotence). That made a sender which signs with an empty
// X-Request-ID fail the relay HMAC verify: the receiver's outer RequestID
// minted an id into the header the inner verifier then read - signed "" !=
// minted -> 403 on auth->identity user lookups and gateway->audit metering.
// SignInternalRequest now mints-and-sets BEFORE signing, so the signed id is
// the id on the wire and the receiver round-trips it unchanged.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// End-to-end shape: sender (SignInternalRequest, no X-Request-ID) ->
// receiver chain RequestID(RelayAuthPathOnly(handler)) with a NON-EMPTY
// secret (dev's empty-secret pass-through must not mask this).
func TestSignInternalRequest_MintBeforeSign_SurvivesReceiverRequestID(t *testing.T) {
	const secret = "r64-p0-regression-secret"

	// Sender side: auth-service calls identity with no request id set.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/search", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	SignInternalRequest(req, "auth-service", []byte(secret))
	if req.Header.Get("X-Request-ID") == "" {
		t.Fatal("SignInternalRequest must mint and set X-Request-ID when absent (signed id == wire id)")
	}

	// Receiver side: the service assembly canon (RequestID outermost) wraps
	// the relay verifier.
	cfg := InternalAuthConfig{Secret: []byte(secret)}
	recv := RequestID(RelayAuthPathOnly(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	// httptest.NewRequest carries the signed headers over only if we replay
	// them: simulate the wire by building the inbound request from the
	// signed one.
	wire := httptest.NewRequest(req.Method, req.URL.Path, nil)
	for k, vs := range req.Header {
		for _, v := range vs {
			wire.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	recv.ServeHTTP(w, wire)

	if w.Code != http.StatusOK {
		t.Fatalf("signed internal request must survive receiver RequestID minting, got %d (relay HMAC torn by request-id propagation)", w.Code)
	}
}

// Sanity: a signature computed over an empty reqID (the OLD sender shape,
// e.g. a pre-deploy sender during rollout) still fails cleanly - the fix is
// mint-before-sign on the sender, not leniency on the verifier.
func TestSignInternalRequest_EmptySignedReqIDStillBound(t *testing.T) {
	const secret = "r64-p0-regression-secret"
	// Hand-craft the old shape: sign WITHOUT setting the header.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/search", nil)
	SignInternalRequest(req, "auth-service", []byte(secret))
	// Strip the minted header but keep the signature: verifier must reject
	// because payload reqID "" != whatever arrives.
	req.Header.Del("X-Request-ID")

	cfg := InternalAuthConfig{Secret: []byte(secret)}
	recv := RelayAuthPathOnly(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	w := httptest.NewRecorder()
	recv.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("signature/id mismatch must still fail closed, got %d", w.Code)
	}
}
