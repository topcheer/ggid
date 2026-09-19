package server

// (#924 R47) Yubico Validation Protocol v2.0 §3 nails: a bare status=OK
// response must NOT pass. The echoed otp/nonce must match the request and
// the response HMAC must verify; no secret_key = fail closed.

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

func r924YubicoServer(t *testing.T, otp, secretKey string, forge string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		nonce := q.Get("nonce")
		if forge == "nonce" {
			nonce = "forged-nonce"
		}
		params := map[string]string{
			"otp":    otp,
			"nonce":  nonce,
			"status": "OK",
			"h":      "ignored-unless-forged",
		}
		if forge == "hmac" {
			params["h"] = "forged-signature"
		}
		if forge == "" {
			keys := make([]string, 0, len(params))
			for k := range params {
				if k == "h" {
					continue
				}
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var sb strings.Builder
			for i, k := range keys {
				if i > 0 {
					sb.WriteByte('&')
				}
				sb.WriteString(k + "=" + params[k])
			}
			mac := hmac.New(sha1.New, []byte(secretKey))
			mac.Write([]byte(sb.String()))
			params["h"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
		}
		var sb strings.Builder
		for k, v := range params {
			fmt.Fprintf(&sb, "%s=%s\n", k, v)
		}
		_, _ = w.Write([]byte(sb.String()))
	}))
}

func TestVerifyYubiKeyOTP_ResponseVerification_R924(t *testing.T) {
	const otp = "ccccccbcjhkjcljlkcecbndthfibfdtcirddtnfhcctk"
	const secret = "r924-yubico-secret"

	// 1. Honest echo + valid HMAC passes.
	srv := r924YubicoServer(t, otp, secret, "")
	defer srv.Close()
	ok, err := verifyYubiKeyOTP(context.Background(), "12345", secret, []string{srv.URL}, otp)
	if err != nil || !ok {
		t.Fatalf("honest response must verify, got ok=%v err=%v", ok, err)
	}

	// 2. Forged nonce echo must fail.
	srv = r924YubicoServer(t, otp, secret, "nonce")
	defer srv.Close()
	if ok, err := verifyYubiKeyOTP(context.Background(), "12345", secret, []string{srv.URL}, otp); ok || err == nil {
		t.Fatalf("nonce mismatch must fail, got ok=%v err=%v", ok, err)
	}

	// 3. Forged HMAC must fail (otp/nonce echo honest, signature wrong).
	srv = r924YubicoServer(t, otp, secret, "hmac")
	defer srv.Close()
	if ok, err := verifyYubiKeyOTP(context.Background(), "12345", secret, []string{srv.URL}, otp); ok || err == nil {
		t.Fatalf("forged response signature must fail, got ok=%v err=%v", ok, err)
	}

	// 4. No secret_key configured: status=OK must NOT pass (fail closed).
	srv = r924YubicoServer(t, otp, "unused", "")
	defer srv.Close()
	if ok, err := verifyYubiKeyOTP(context.Background(), "12345", "", []string{srv.URL}, otp); ok || err == nil {
		t.Fatalf("unsigned client must fail closed, got ok=%v err=%v", ok, err)
	}
}
