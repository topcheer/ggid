// Package conf holds configuration types for the OAuth/OIDC Service.
package conf

import (
	"time"
)

// Config holds all configuration for the OAuth Service.
type Config struct {
	HTTP struct {
		Addr    string        `yaml:"addr"`
		Timeout time.Duration `yaml:"timeout"`
	} `yaml:"http"`

	GRPC struct {
		Addr    string        `yaml:"addr"`
		Timeout time.Duration `yaml:"timeout"`
	} `yaml:"grpc"`

	Database DBConfig `yaml:"database"`

	// OAuth/OIDC configuration
	Issuer         string        `yaml:"issuer"`           // e.g. https://auth.ggid.dev
	PrivateKeyPath string        `yaml:"private_key_path"` // RSA private key for signing
	PublicKeyPath  string        `yaml:"public_key_path"`  // RSA public key for JWKS
	CodeTTL        time.Duration `yaml:"code_ttl"`         // authorization code lifetime
	AccessTokenTTL time.Duration `yaml:"access_token_ttl"` // (#591 F1 R31) access-token lifetime; aligns oauth grants with auth's configurable access_token_ttl (both default 15m)
	RequirePKCE    bool          `yaml:"require_pkce"`     // force PKCE for all authorization_code flows

	// RequireEmailVerification makes the password grant refuse an account whose
	// email is not verified. It stands for the auth service's
	// AUTH_REQUIRE_EMAIL_VERIFICATION at the token endpoint: that grant is a
	// password login too, and a link nobody opened must not become a token by
	// this route. Off by default, like the auth service's switch, so that
	// turning the feature on stays one deliberate step.
	RequireEmailVerification bool `yaml:"require_email_verification"`
}

// DBConfig holds database connection parameters.
type DBConfig struct {
	URL             string        `yaml:"url"`
	MaxConns        int32         `yaml:"max_conns"`
	MinConns        int32         `yaml:"min_conns"`
	MaxConnLifetime time.Duration `yaml:"max_conn_lifetime"`
	MaxConnIdleTime time.Duration `yaml:"max_conn_idle_time"`
}

// Default returns sensible default configuration.
func Default() *Config {
	cfg := &Config{}
	cfg.HTTP.Addr = ":9005"
	cfg.GRPC.Addr = ":9006"
	cfg.Issuer = "http://localhost:9005"
	cfg.PrivateKeyPath = "configs/rsa_private.pem"
	cfg.PublicKeyPath = "configs/rsa_public.pem"
	cfg.CodeTTL = 10 * time.Minute
	cfg.AccessTokenTTL = 15 * time.Minute
	cfg.Database.URL = "postgres://ggid:ggid@localhost:5432/ggid?sslmode=disable"
	cfg.Database.MaxConns = 20
	cfg.Database.MinConns = 2
	cfg.Database.MaxConnLifetime = time.Hour
	cfg.Database.MaxConnIdleTime = 30 * time.Minute
	return cfg
}
