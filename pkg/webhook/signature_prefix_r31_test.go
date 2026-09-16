package webhook

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#533 A3 R31) Round-trip pins: the notification dispatcher signs with
// SignatureHeaderPrefix+SignPayload, and VerifySignature/VerifyRequest must
// accept that format (they used to expect bare hex only, so the "official"
// verifier rejected every legitimate dispatcher payload).
func TestVerifySignature_PrefixedRoundTrip(t *testing.T) {
	payload := []byte(`{"event":"user.created"}`)
	secret := "whsec-test"

	prefixed := SignatureHeaderPrefix + SignPayload(payload, secret)
	if !VerifySignature(payload, prefixed, secret) {
		t.Fatalf("prefixed (dispatcher format) signature rejected")
	}

	// Bare hex (the historically documented format) stays accepted.
	bare := SignPayload(payload, secret)
	if !VerifySignature(payload, bare, secret) {
		t.Fatalf("bare-hex signature rejected")
	}

	// Wrong secret must fail in both formats.
	if VerifySignature(payload, SignatureHeaderPrefix+SignPayload(payload, "other"), secret) {
		t.Fatalf("wrong-secret prefixed signature accepted")
	}
}

// VerifyRequest must read the full body even when chunked (ContentLength -1):
// the old single-Read implementation truncated large bodies and panicked on
// make([]byte, -1).
func TestVerifyRequest_ChunkedBody(t *testing.T) {
	payload := strings.Repeat(`{"k":"v"},`, 5000) + `{"k":"end"}` // ~50KB, forces chunking
	secret := "whsec-test"
	sig := SignPayload([]byte(payload), secret)

	req := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(payload))
	req.Header.Set("X-GGID-Signature", SignatureHeaderPrefix+sig)
	req.ContentLength = -1 // chunked

	if err := VerifyRequest(req, secret); err != nil {
		t.Fatalf("chunked body verification failed: %v", err)
	}
}
