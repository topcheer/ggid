package notification

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/pkg/webhook"
)

// (#533 A3 R31) Pins the dispatcher's signature header format: the signing
// moved from an inline HMAC twin to pkg/webhook.SignPayload, and the wire
// format must stay "sha256="+hex (prefixed) so existing receivers keep
// verifying. The round-trip also proves the "official" verifier accepts the
// dispatcher's actual output - the two had drifted formats before.
func TestDispatcher_WebhookSignatureHeader_RoundTrip(t *testing.T) {
	var gotSig string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-GGID-Signature")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	d := NewDispatcher(nil, &WebhookConfig{URL: srv.URL, Secret: "whsec-roundtrip"})
	n := &Notification{Type: "sig_pin", Subject: "sig-pin", Message: "hello"}
	results := d.Dispatch(context.Background(), n)
	if len(results) == 0 || !results[0].Success {
		t.Fatalf("dispatch failed: %v", results)
	}

	if gotSig == "" {
		t.Fatalf("X-GGID-Signature header missing")
	}
	// Wire format pin: prefixed hex, exactly what webhook.SignatureHeaderPrefix
	// produces - not the bare-hex format that receivers reject.
	if !hasPrefix(gotSig, webhook.SignatureHeaderPrefix) {
		t.Fatalf("signature %q lacks the %q prefix (wire-format drift)", gotSig, webhook.SignatureHeaderPrefix)
	}
	// Round-trip: the pkg/webhook verifier must accept the dispatcher's output.
	if !webhook.VerifySignature(gotBody, gotSig, "whsec-roundtrip") {
		t.Fatalf("pkg/webhook.VerifySignature rejected the dispatcher's signature - format drift between signer and verifier")
	}
	// Wrong secret must fail (proves the signature actually covers the body).
	if webhook.VerifySignature(gotBody, gotSig, "other-secret") {
		t.Fatalf("signature verified with the wrong secret")
	}
}

func hasPrefix(s, p string) bool {
	return len(s) >= len(p) && s[:len(p)] == p
}
