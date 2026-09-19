package middleware

// (R47) strict body binding for InternalAuth: the V2 signature binds the
// SHA-256 body digest into the signed domain, closing the same-path
// body-swap replay inside the 120s window. SignInternalRequestStrict emits
// both V1+V2 so mixed fleets verify during rollout.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func r47FinalHandler(t *testing.T, wantBody string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		if buf.String() != wantBody {
			t.Fatalf("downstream body corrupted: got %q want %q", buf.String(), wantBody)
		}
		w.WriteHeader(http.StatusOK)
	})
}

func TestInternalAuth_StrictBodyBinding_RoundTripAndTamper_R47(t *testing.T) {
	secret := []byte("r47-test-secret-0123456789")
	const body = `{"x":1}`
	final := r47FinalHandler(t, body)
	mw := InternalAuth(InternalAuthConfig{Secret: secret, StrictBodyBinding: true})(final)

	makeReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/internal/test", strings.NewReader(body))
		SignInternalRequestStrict(req, "auth", secret)
		return req
	}

	// 1. Clean round trip passes and the body survives verification.
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, makeReq())
	if rr.Code != http.StatusOK {
		t.Fatalf("strict round trip must pass, got %d: %s", rr.Code, rr.Body.String())
	}

	// 2. Body swapped after signing (digest now stale) must 403.
	req := makeReq()
	req.Body = io.NopCloser(strings.NewReader(`{"x":999}`))
	rr = httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("body swap must be rejected, got %d", rr.Code)
	}

	// 3. Forged digest header (digest matches the NEW body, but the V2
	// signature was computed over the OLD digest) must 403.
	req = makeReq()
	newBody := `{"x":999}`
	req.Body = io.NopCloser(strings.NewReader(newBody))
	req.Header.Set(InternalAuthHeaderBodyDigest, sha256HexForTest_R47(newBody))
	rr = httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("forged digest must fail V2 signature, got %d", rr.Code)
	}

	// 4. Legacy-only signer (SignInternalRequest) against a strict verifier: 403.
	req = httptest.NewRequest(http.MethodPost, "/internal/test", strings.NewReader(body))
	SignInternalRequest(req, "auth", secret)
	rr = httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("strict verifier must require V2 headers, got %d", rr.Code)
	}

	// 5. Mixed rollout: a strict-signed request passes a LEGACY verifier (V1).
	legacy := InternalAuth(InternalAuthConfig{Secret: secret})(final)
	rr = httptest.NewRecorder()
	legacy.ServeHTTP(rr, makeReq())
	if rr.Code != http.StatusOK {
		t.Fatalf("legacy verifier must accept strict-signed request (V1), got %d: %s", rr.Code, rr.Body.String())
	}

	// 6. The strict path still honors the replay window before V2 verify.
	req = makeReq()
	req.Header.Set(InternalAuthHeaderTimestamp,
		strconv.FormatInt(time.Now().Unix()-int64(defaultReplayWindow)-10, 10))
	rr = httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("stale timestamp must be rejected before V2 verify, got %d", rr.Code)
	}

	// 7. Tampered V2 signature (flip one hex char) must 403.
	req = makeReq()
	sigV2 := req.Header.Get(InternalAuthHeaderSignatureV2)
	flipped := "0" + sigV2[1:]
	if flipped == sigV2 {
		flipped = "1" + sigV2[1:]
	}
	req.Header.Set(InternalAuthHeaderSignatureV2, flipped)
	rr = httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tampered V2 signature must be rejected, got %d", rr.Code)
	}
}

func sha256HexForTest_R47(s string) string {
	return hexEncode_R47(sha256Sum([]byte(s)))
}

func hexEncode_R47(b []byte) string {
	const hexDigits = "0123456789abcdef"
	var sb strings.Builder
	for _, by := range b {
		sb.WriteByte(hexDigits[by>>4])
		sb.WriteByte(hexDigits[by&0x0f])
	}
	return sb.String()
}
