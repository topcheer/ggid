// Package webhook provides utilities for verifying webhook payload signatures.
// SDK consumers use this to verify that webhook events came from GGID.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// SignatureHeaderPrefix is the prefix the notification dispatcher puts in
// front of the hex digest in X-GGID-Signature ("sha256="+hex, the GitHub
// convention). (#533 A3 R31) VerifySignature accepts both the prefixed and
// the bare-hex formats, so SDK consumers verify real dispatcher payloads.
const SignatureHeaderPrefix = "sha256="

// VerifySignature verifies the HMAC-SHA256 signature of a webhook payload.
//
// GGID signs webhook payloads with HMAC-SHA256 using the webhook's secret.
// The signature is sent in the X-GGID-Signature header as hex-encoded.
//
// Usage (Go SDK):
//
//	body, _ := io.ReadAll(r.Body)
//	sig := r.Header.Get("X-GGID-Signature")
//	if !webhook.VerifySignature(body, sig, "your-webhook-secret") {
//	    http.Error(w, "invalid signature", http.StatusUnauthorized)
//	    return
//	}
//
// Usage (Node SDK):
//
//	import crypto from 'crypto';
//	function verifySignature(body, signature, secret) {
//	    const expected = crypto.createHmac('sha256', secret).update(body).digest('hex');
//	    return crypto.timingSafeEqual(Buffer.from(signature), Buffer.from(expected));
//	}
//
// Usage (Python SDK):
//
//	import hmac, hashlib
//	def verify_signature(body: bytes, signature: str, secret: str) -> bool:
//	    expected = hmac.new(secret.encode(), body, hashlib.sha256).hexdigest()
//	    return hmac.compare_digest(signature, expected)
func VerifySignature(payload []byte, signature string, secret string) bool {
	if signature == "" || secret == "" {
		return false
	}
	// (#533 A3 R31) The dispatcher sends "sha256="+hex; bare hex (the
	// format this package used to document) stays accepted.
	signature = strings.TrimPrefix(signature, SignatureHeaderPrefix)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expectedSig := hex.EncodeToString(mac.Sum(nil))

	// Constant-time comparison to prevent timing attacks
	return hmac.Equal([]byte(signature), []byte(expectedSig))
}

// VerifyRequest is a convenience wrapper that extracts the signature header
// and body from an HTTP request, then verifies it.
func VerifyRequest(r *http.Request, secret string) error {
	sig := r.Header.Get("X-GGID-Signature")
	if sig == "" {
		sig = r.Header.Get("X-GGID-Signature-256") // Alternate header
	}
	if sig == "" {
		return fmt.Errorf("missing X-GGID-Signature header")
	}

	// Read the full body. (#533 A3 R31) The old code allocated
	// r.ContentLength bytes and did a single Read: bodies larger than the
	// buffer were silently truncated and chunked bodies (ContentLength -1)
	// panicked on make([]byte, -1).
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("failed to read body: %w", err)
	}

	if !VerifySignature(body, sig, secret) {
		return fmt.Errorf("invalid signature")
	}
	return nil
}

// SignPayload signs a payload with HMAC-SHA256 for outbound webhooks.
// This is used by the GGID webhook dispatcher to sign events.
func SignPayload(payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
