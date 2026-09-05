package middleware

// (R152) regression: a kid miss must trigger one immediate rate-limited JWKS
// fetch and retry - previously a post-rotation token was rejected by every
// gateway pod until the 15m ticker caught up (sa-323 found, sa-325 verified).

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func r152JWKSKid(kid string) (n string) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	return base64.RawURLEncoding.EncodeToString(key.N.Bytes())
}

func TestJWKSClient_KidMissTriggersRefresh(t *testing.T) {
	var rotated atomic.Bool
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		kid := "old-kid"
		if rotated.Load() {
			kid = "new-kid"
		}
		json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{"kty": "RSA", "use": "sig", "kid": kid, "n": r152JWKSKid(kid), "e": "AQAB"},
			},
		})
	}))
	defer srv.Close()

	client, err := NewJWKSClient(srv.URL, "")
	if err != nil || client == nil {
		t.Fatalf("JWKS construction failed: %v", err)
	}
	if _, err := client.GetKey("old-kid"); err != nil {
		t.Fatalf("pre-rotation key must resolve: %v", err)
	}

	// Simulate issuer-side rotation: the next fetch publishes the new kid.
	rotated.Store(true)
	before := fetches.Load()

	if _, err := client.GetKey("new-kid"); err != nil {
		t.Fatalf("kid miss must refresh and resolve the rotated key: %v", err)
	}
	if fetches.Load() <= before {
		t.Fatalf("kid miss must trigger an immediate refresh fetch (before=%d after=%d)", before, fetches.Load())
	}
}

func TestJWKSClient_RefreshOnMissRateLimited(t *testing.T) {
	client := &JWKSClient{jwksURL: "http://127.0.0.1:1"}
	client.lastMissRefresh = time.Now()
	// Within the 30s window: refreshOnMiss must not attempt a fetch (and
	// must not block on the unroutable address).
	done := make(chan struct{})
	go func() {
		client.refreshOnMiss()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("rate-limited refreshOnMiss must return without fetching")
	}
}
