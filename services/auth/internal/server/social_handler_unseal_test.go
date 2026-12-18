package server

import (
	"os"
	"strings"
	"testing"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
)

// Social login reads client_secret from tenant_idp_configs.config_json, where
// the identity service's idp-config API stores it sealed ("enc:" prefix). The
// reader must unseal it, otherwise the sealed blob is sent to the provider as
// the OAuth client secret and every token exchange fails.

func TestUnsealClientSecret_RoundTrip(t *testing.T) {
	if os.Getenv("GGID_ENCRYPTION_KEY") == "" {
		t.Setenv("GGID_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	}
	const plain = "top-oauth-secret"
	sealed, err := ggidcrypto.EncryptTOTPSecret(plain)
	if err != nil {
		t.Skipf("no encryption key available in this process: %v", err)
	}
	if !strings.HasPrefix(sealed, sealedSecretPrefix) {
		t.Fatalf("expected sealed value to carry %q prefix, got %q", sealedSecretPrefix, sealed)
	}

	cfg := &socialLoginConfig{ClientID: "cid", ClientSecret: sealed}
	if err := unsealClientSecret(cfg); err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if cfg.ClientSecret != plain {
		t.Fatalf("client_secret not unsealed: got %q", cfg.ClientSecret)
	}
	if cfg.ClientID != "cid" {
		t.Fatalf("client_id must be untouched, got %q", cfg.ClientID)
	}
}

func TestUnsealClientSecret_PlainPassthrough(t *testing.T) {
	cfg := &socialLoginConfig{ClientID: "cid", ClientSecret: "legacy-plain"}
	if err := unsealClientSecret(cfg); err != nil {
		t.Fatalf("plain value must not error: %v", err)
	}
	if cfg.ClientSecret != "legacy-plain" {
		t.Fatalf("plain value must be unchanged, got %q", cfg.ClientSecret)
	}
}

func TestUnsealClientSecret_NilAndEmpty(t *testing.T) {
	if err := unsealClientSecret(nil); err != nil {
		t.Fatalf("nil config: %v", err)
	}
	if err := unsealClientSecret(&socialLoginConfig{}); err != nil {
		t.Fatalf("empty secret: %v", err)
	}
}

func TestUnsealClientSecret_TamperedFails(t *testing.T) {
	if os.Getenv("GGID_ENCRYPTION_KEY") == "" {
		t.Setenv("GGID_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	}
	sealed, err := ggidcrypto.EncryptTOTPSecret("top-oauth-secret")
	if err != nil {
		t.Skipf("no encryption key available in this process: %v", err)
	}
	// Flip the last base64 character so the GCM tag no longer verifies.
	tampered := sealed[:len(sealed)-1] + "A"
	if tampered == sealed {
		tampered = sealed[:len(sealed)-1] + "B"
	}
	cfg := &socialLoginConfig{ClientID: "cid", ClientSecret: tampered}
	if err := unsealClientSecret(cfg); err == nil {
		t.Fatal("tampered sealed secret must not silently pass")
	}
}
