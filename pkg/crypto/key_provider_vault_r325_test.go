package crypto

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// (#570 E1 R325) fetchPublicKey against a fake Vault /transit/keys
// endpoint. The historical `.(json.Number)` single-result assertion
// panicked on every successful read because the decoder never enabled
// UseNumber (stdlib decodes numbers as float64) - a startup crash on
// vault-configured boots.
func TestVaultFetchPublicKey_Float64Decode_R325(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"type":           "ed25519",
				"latest_version": 2, // stdlib decodes as float64, NOT json.Number
				"keys": map[string]any{
					"1": map[string]any{"public_key": pubPEM},
					"2": map[string]any{"public_key": pubPEM},
				},
			},
		})
	}))
	defer srv.Close()

	p := &vaultTransitKeyProvider{
		cfg: VaultTransitConfig{Address: srv.URL, KeyName: "test-key"},
		http: &http.Client{
			Timeout: 5 * time.Second,
		},
	}
	gotPub, alg, err := p.fetchPublicKey(context.Background())
	if err != nil {
		t.Fatalf("fetchPublicKey failed: %v (#570 E1 R325 - assertion must tolerate float64 decode)", err)
	}
	if alg != "EdDSA" {
		t.Fatalf("alg = %q want EdDSA (#570 E1 R325)", alg)
	}
	if string(gotPub.(ed25519.PublicKey)) != string(pub) {
		t.Fatal("public key mismatch (#570 E1 R325)")
	}
}
