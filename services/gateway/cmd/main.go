// Package main is the entry point for the GGID API Gateway.
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/pkg/sysconfig"
	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
	"github.com/ggid/ggid/services/gateway/internal/router"

	"github.com/redis/go-redis/v9"
	"log/slog"
)

// Password pepper must match auth/identity/oauth for API key hash verification.
func init() {
	if pepper := os.Getenv("PASSWORD_PEPPER"); pepper != "" {
		crypto.SetPepper(pepper)
	} else {
		env := os.Getenv("GGID_ENV")
		if env != "test" && env != "dev" {
			log.Fatal("PASSWORD_PEPPER must be set in non-dev environments (GGID_ENV != test/dev)")
		}
		log.Println("WARNING: PASSWORD_PEPPER not set — password verification may be inconsistent with auth service")
	}
}

func main() {
	cfg := config.LoadFromEnv(config.Default())

	// SECURITY: warn on empty JWT issuer/audience in production.
	// Empty values cause jwt/v5 to skip issuer/audience validation entirely,
	// enabling cross-environment token replay attacks.
	env := os.Getenv("GGID_ENV")
	if env != "test" && env != "dev" {
		if cfg.JWTIssuer == "" {
			env := os.Getenv("GGID_ENV")
			if env != "test" && env != "dev" {
				log.Fatal("GATEWAY_JWT_ISSUER must be set in non-dev environments")
			}
			log.Println("WARNING: GATEWAY_JWT_ISSUER not set — dev mode")
		}
		if cfg.JWTAudience == "" {
			env := os.Getenv("GGID_ENV")
			if env != "test" && env != "dev" {
				log.Fatal("GATEWAY_JWT_AUDIENCE must be set in non-dev environments")
			}
			log.Println("WARNING: GATEWAY_JWT_AUDIENCE not set — dev mode")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Initialize JWT key client (JWKS or static public key)
	jwks, err := middleware.NewJWKSClient(cfg.JWKSURL, cfg.PublicKeyPath)
	if err != nil {
		log.Fatalf("failed to initialize JWKS client: %v", err)
	}
	log.Printf("JWT key loaded (kid=%s)", jwks.KeyID())

	// Start background JWKS refresh (every 15 min) if using JWKS URL
	if cfg.JWKSURL != "" {
		jwks.StartRefresh(ctx, 15*time.Minute)
	}

	// Initialize key provider for dynamic JWKS serving (local default, PKCS#11 via GGID_KEY_PROVIDER).
	privateKeyPath := defaultPrivateKeyPath(cfg.PublicKeyPath)
	providerType := envOrDefault("GGID_KEY_PROVIDER", "local")
	if providerType == "local" {
		if err := ensureLocalKeyPair(privateKeyPath, cfg.PublicKeyPath); err != nil {
			log.Fatalf("failed to ensure local key pair: %v", err)
		}
	}
	keyProvider, err := crypto.NewKeyProvider(ctx, crypto.KeyProviderConfig{
		Provider: providerType,
		Local: crypto.LocalKeyProviderConfig{
			PrivateKeyPath: privateKeyPath,
			PublicKeyPath:  cfg.PublicKeyPath,
		},
	})
	if err != nil {
		log.Fatalf("failed to initialize key provider: %v", err)
	}
	defer keyProvider.Close()
	jwks.SetKeyProvider(keyProvider)
	log.Printf("key provider wired to JWKS endpoint (kid=%s)", keyProvider.Metadata().KeyID)

	// Connect to Redis for sysconfig hot-reload (optional — gateway degrades gracefully without it)
	redisAddr := os.Getenv("REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "localhost:6379"
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		PoolSize:     20,
		MinIdleConns: 5,
		MaxRetries:   3,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
		PoolTimeout:  4 * time.Second,
		TLSConfig:    redisTLSConfig(),
	})
	var store sysconfig.Store
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Printf("Warning: Redis not available for gateway sysconfig (using defaults): %v", err)
		store = sysconfig.NewStore(nil, nil) // DB-less, defaults only
	} else {
		log.Printf("connected to Redis for sysconfig")
		store = sysconfig.NewStore(nil, rdb) // Gateway uses Redis cache only; DB writes go through auth service
	}

	// Create gateway router
	gw := router.New(cfg, jwks)
	gw.SetSysconfigStore(store)
	// (#718 F2 R34) resolve tenants.plan so stage-2 tier overrides
	// (pro/enterprise) are reachable for verified tenants.
	planResolver := newPgPlanResolver(cfg.DatabaseURL)
	defer planResolver.Close()
	gw.SetTenantPlanResolver(planResolver)

	// CAE: wire jti blocklist for continuous access evaluation
	jtiBL := auth.NewJTIBlocklist(rdb)
	// (R145 ledger) pipelined variant: watermark GET + jti ZScore in one
	// Redis round trip instead of two serial RTTs on every authenticated
	// request. Fail-closed semantics unchanged.
	gw.SetCAECheck(middleware.CAECheckWatermarkPipelined(jtiBL.CheckCAE))
	log.Println("Gateway: CAE jti blocklist enabled")

	// Dynamic RBAC (ADR-dynamic-rbac): role_route_permissions-driven access
	// control with Redis cache; falls back to hardcoded prefixes when no data.
	rbacResolver := middleware.NewRBACResolver(rdb, cfg.DatabaseURL)
	middleware.SetRBACResolver(rbacResolver)
	go rbacResolver.WarmStart(ctx)
	middleware.StartRBACInvalidationListener(ctx, rdb)
	log.Println("Gateway: dynamic RBAC resolver enabled (hardcoded fallback active)")

	// DB-backed API key validation
	apiKeyValidator := middleware.NewDBAPIKeyValidator(ctx, cfg.DatabaseURL)
	if apiKeyValidator != nil {
		gw.SetAPIKeyValidator(apiKeyValidator)
		log.Println("Gateway: API key authentication enabled (DB-backed)")
	}

	gw.PrintRoutes()

	// HTTP server
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           gw.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// ReadTimeout/WriteTimeout intentionally omitted — Go 1.25 http.Server
		// uses them as hard deadlines that force Connection: close, causing
		// HTTP/2 INTERNAL_ERROR. Per-route timeouts handled by TimeoutMiddleware.
		IdleTimeout: cfg.IdleTimeout,
	}

	go func() {
		log.Printf("API Gateway listening on %s", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Graceful shutdown: SIGTERM → stop accepting new requests →
	// wait for in-flight requests (max 30s) → exit
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("received shutdown signal, draining in-flight requests...")
	shutdown.New(&shutdown.Resources{HTTPServer: srv}).Execute()

	// srv.Shutdown closes the listener (no new connections accepted)
	// and waits for active requests to complete.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("forced shutdown after 30s timeout: %v", err)
	}

	// Cancel background context (JWKS refresh goroutines)
	cancel()
	// (#786 V4 R32) stop the API-key validator janitor and release its
	// pool - previously leaked until process exit.
	if apiKeyValidator != nil {
		apiKeyValidator.Close()
	}
	// Stop rate limiter cleanup goroutine
	gw.StopRateLimiterCleanup()
	gw.CloseAccessLog()
	log.Println("API Gateway stopped gracefully")
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

func defaultPrivateKeyPath(publicKeyPath string) string {
	if len(publicKeyPath) > 10 && publicKeyPath[len(publicKeyPath)-10:] == "public.pem" {
		return publicKeyPath[:len(publicKeyPath)-10] + "private.pem"
	}
	return "configs/rsa_private.pem"
}

// ensureLocalKeyPair generates an RSA key pair on disk ONLY in dev mode.
// In production, missing keys are a fatal error.
func ensureLocalKeyPair(privateKeyPath, publicKeyPath string) error {
	if _, err := os.Stat(privateKeyPath); err == nil {
		return nil
	}
	// Key file missing.
	if os.Getenv("GGID_DEV_MODE") != "true" {
		return fmt.Errorf("RSA private key not found at %s — inject via secret mount (do not auto-generate in production)", privateKeyPath)
	}
	log.Printf("[DEV] Generating RSA key pair for local development: %s", privateKeyPath)
	_ = os.MkdirAll(filepath.Dir(privateKeyPath), 0o700)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate RSA key: %w", err)
	}
	privData := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := os.WriteFile(privateKeyPath, privData, 0o600); err != nil {
		return fmt.Errorf("write private key: %w", err)
	}
	pubBytes, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return fmt.Errorf("marshal public key: %w", err)
	}
	pubData := pem.EncodeToMemory(&pem.Block{
		Type:  "PUBLIC KEY",
		Bytes: pubBytes,
	})
	_ = os.MkdirAll(filepath.Dir(publicKeyPath), 0o700)
	if err := os.WriteFile(publicKeyPath, pubData, 0o644); err != nil {
		return fmt.Errorf("write public key: %w", err)
	}
	log.Printf("Generated new RSA key pair: %s + %s", privateKeyPath, publicKeyPath)
	return nil
}

// redisTLSConfig returns a TLS config for Redis connections when REDIS_TLS=true.
// Returns nil (no TLS) by default for local development deployments.
func redisTLSConfig() *tls.Config {
	if os.Getenv("REDIS_TLS") != "true" {
		return nil
	}
	// SECURITY: InsecureSkipVerify must NEVER be true in production.
	skipVerify := os.Getenv("REDIS_TLS_SKIP_VERIFY") == "true"
	if skipVerify && os.Getenv("GGID_ENV") != "test" && os.Getenv("GGID_ENV") != "dev" {
		slog.Error("REDIS_TLS_SKIP_VERIFY is not allowed in production; enabling strict TLS")
		skipVerify = false
	}
	return &tls.Config{
		InsecureSkipVerify: skipVerify,
		MinVersion:         tls.VersionTLS12,
	}
}
