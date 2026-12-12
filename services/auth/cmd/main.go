// Package main is the entry point for the GGID Auth Service.
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ggid/ggid/pkg/audit"
	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/email"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/rbac"
	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/pkg/sysconfig"
	"github.com/ggid/ggid/pkg/truststore"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/ggid/ggid/services/auth/internal/server"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/ggid/ggid/services/auth/internal/tap"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// redisTLSConfig returns a TLS config for Redis when REDIS_TLS=true.
func redisTLSConfig() *tls.Config {
	if os.Getenv("REDIS_TLS") != "true" {
		return nil
	}
	skipVerify := os.Getenv("REDIS_TLS_SKIP_VERIFY") == "true"
	if skipVerify && os.Getenv("GGID_ENV") != "test" && os.Getenv("GGID_ENV") != "dev" {
		log.Printf("REDIS_TLS_SKIP_VERIFY not allowed in production; enabling strict TLS")
		skipVerify = false
	}
	return &tls.Config{
		InsecureSkipVerify: skipVerify,
		MinVersion:         tls.VersionTLS12,
	}
}

func main() {
	cfg := conf.LoadFromEnv(conf.Default())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Connect to PostgreSQL with explicit pool configuration
	config, err := pgxpool.ParseConfig(cfg.Database.URL)
	if err != nil {
		log.Fatalf("failed to parse database config: %v", err)
	}
	// (#350 R163) unconditional: ParseConfig NEVER returns MaxConns==0 - it
	// defaults to greater(4, NumCPU) (pgxpool pool.go:19,:381-384), so the old
	// `if == 0` guard was dead code and auth (the highest DB-pressure
	// service: login/refresh/MFA/JTI/session writes + RLS SET per acquire)
	// silently ran on a 4-connection pool on 4-CPU pods. Mirror identity
	// cmd/main.go:47 which sets 20 unconditionally.
	config.MaxConns = 20
	if config.MinConns == 0 {
		config.MinConns = 5
	}
	if config.MaxConnLifetime == 0 {
		config.MaxConnLifetime = 30 * time.Minute
	}
	if config.MaxConnIdleTime == 0 {
		config.MaxConnIdleTime = 5 * time.Minute
	}
	rls.ApplyRLSHooks(config)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("database ping failed: %v", err)
	}
	log.Println("connected to PostgreSQL")

	// 2. Connect to Redis
	rdb := redis.NewClient(&redis.Options{
		Addr:         cfg.Redis.Addr,
		Password:     cfg.Redis.Password,
		DB:           cfg.Redis.DB,
		PoolSize:     20,
		MinIdleConns: 5,
		MaxRetries:   3,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
		PoolTimeout:  4 * time.Second,
		TLSConfig:    redisTLSConfig(),
	})
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("redis ping failed: %v", err)
	}
	log.Println("connected to Redis")

	// 3. Build repositories
	credRepo := repository.NewCredentialRepository(pool)
	sessionRepo := repository.NewSessionRepository(pool)
	refreshRepo := repository.NewRefreshTokenRepository(pool)

	// 3a. Initialize key provider (local default, PKCS#11 via GGID_KEY_PROVIDER env)
	keyProvider, err := initKeyProvider(ctx, cfg.JWT)
	if err != nil {
		log.Fatalf("failed to initialize key provider: %v", err)
	}
	defer keyProvider.Close()
	log.Printf("key provider ready (kid=%s)", keyProvider.Metadata().KeyID)

	// 4. Build services
	tokenService, err := service.NewTokenService(
		keyProvider,
		cfg.JWT.Issuer,
		cfg.JWT.Audience,
		cfg.JWT.AccessTokenTTL,
		refreshRepo,
		rdb,
	)
	if err != nil {
		log.Fatalf("failed to create token service: %v", err)
	}
	log.Printf("JWT key loaded (kid=%s)", tokenService.KeyID())

	sessionService := service.NewSessionService(sessionRepo)
	passwordService := service.NewPasswordService(cfg.Password, credRepo, rdb)
	rateLimiter := service.NewRateLimiter(rdb)

	// 5. Build auth provider chain (local + optional LDAP)
	// Wire password pepper from env var (security hardening, P0).
	// PASSWORD_PEPPER must be set in production — missing pepper means
	// passwords are hashed without the HMAC pre-hash step, making them more
	// vulnerable to rainbow-table and precomputation attacks.
	pepper := os.Getenv("PASSWORD_PEPPER")
	if pepper == "" {
		if os.Getenv("GGID_DEV_MODE") == "true" {
			slog.Warn("PASSWORD_PEPPER not set — running in dev mode without pepper (reduced security)")
		} else {
			slog.Error("PASSWORD_PEPPER not set — refusing to start in production. Set PASSWORD_PEPPER or GGID_DEV_MODE=true for local development.")
			os.Exit(1)
		}
	} else {
		crypto.SetPepper(pepper)
		slog.Info("Password pepper enabled (HMAC-SHA256 pre-hash)")
	}
	localProvider := service.NewLocalProvider(credRepo, cfg.Password)

	var providers []authprovider.Provider
	providers = append(providers, localProvider)

	// Wire LDAP provider when LDAP_URL is configured.
	if ldapURL := os.Getenv("LDAP_URL"); ldapURL != "" {
		ldapCfg := authprovider.LDAPConfig{
			ServerURL:     ldapURL,
			BindDN:        os.Getenv("LDAP_BIND_DN"),
			BindPassword:  os.Getenv("LDAP_BIND_PASSWORD"),
			BaseDN:        os.Getenv("LDAP_BASE_DN"),
			UserFilter:    os.Getenv("LDAP_USER_FILTER"),
			StartTLS:      os.Getenv("LDAP_START_TLS") == "true",
			AutoProvision: os.Getenv("LDAP_AUTO_PROVISION") == "true",
		}
		if ldapCfg.BaseDN == "" {
			ldapCfg.BaseDN = "dc=corp,dc=local"
		}
		if ldapCfg.UserFilter == "" {
			ldapCfg.UserFilter = "(&(objectClass=inetOrgPerson)(uid=%s))"
		}

		ldapProvider, err := authprovider.NewLDAPProvider(ldapCfg)
		if err != nil {
			log.Printf("WARNING: failed to create LDAP provider, skipping: %v", err)
		} else {
			// Wire trust store CA pool for custom CA support
			if ts := loadTrustStoreCAs(ctx, pool); ts != nil {
				if cp, err := ts.CertPool(); err == nil {
					ldapProvider.SetCAPool(cp)
					log.Printf("Trust store CA pool wired to LDAP provider")
				}
			}
			providers = append(providers, ldapProvider)
			log.Printf("LDAP provider configured: server=%s base=%s filter=%s",
				ldapCfg.ServerURL, ldapCfg.BaseDN, ldapCfg.UserFilter)
		}
	}

	chain := authprovider.NewChain(providers...)
	log.Printf("Auth provider chain: %d provider(s) configured", len(providers))

	// 5a. Build MFA service
	mfaRepo := repository.NewPGMFADeviceRepository(pool)

	// 5b. Backup code service (PostgreSQL-backed for persistence)
	backupCodeRepo := service.NewPgBackupCodeRepo(pool)
	// Ensure schema exists at startup.
	if pgRepo, ok := backupCodeRepo.(*service.PgBackupCodeRepo); ok {
		if err := pgRepo.EnsureSchema(ctx); err != nil {
			log.Printf("WARNING: backup_codes schema setup failed (non-fatal): %v", err)
		} else {
			log.Println("backup_codes table ensured")
		}
	}
	backupCodeService := service.NewBackupCodeService(backupCodeRepo)

	// MFA service with backup-code cascade wired in — disabling MFA now
	// also removes orphaned backup codes (R151: repo existed but was
	// never passed, so the cleanup silently never ran in production).
	mfaService := service.NewMFAServiceWithBackupCodes(mfaRepo, backupCodeRepo)

	// 6. Build identity client (HTTP-based, connects to Identity Service)
	var identityClient service.IdentityClient
	identityURL := os.Getenv("IDENTITY_SERVICE_URL")
	if identityURL != "" {
		identityClient = service.NewHTTPIdentityClient(identityURL)
		log.Printf("Identity client configured: %s", identityURL)
	} else {
		identityClient = service.NewNoopIdentityClient()
		log.Printf("Identity client not configured (IDENTITY_SERVICE_URL not set), using degraded mode")
	}

	// 7. Build auth service
	authSvc := service.NewAuthService(
		cfg, chain, credRepo,
		tokenService, sessionService, passwordService,
		rateLimiter, identityClient,
		mfaService,
	)

	// 7a. Configure the mail sender when SMTP is configured.
	// The repository-wide SMTP_* convention: HOST, PORT (587 by default),
	// USER and PASS for authentication, FROM as the sender address, TLS_MODE
	// (starttls by default, tls, or none). Without USER nothing is
	// authenticated, which suits a local sink.
	smtpHost := os.Getenv("SMTP_HOST")
	if smtpHost != "" {
		smtpPort := 587
		if p := os.Getenv("SMTP_PORT"); p != "" {
			fmt.Sscanf(p, "%d", &smtpPort)
		}
		mailer := email.NewSMTPSender(email.Config{
			Host:     smtpHost,
			Port:     smtpPort,
			Username: os.Getenv("SMTP_USER"),
			Password: os.Getenv("SMTP_PASS"),
			From:     os.Getenv("SMTP_FROM"),
			TLSMode:  os.Getenv("SMTP_TLS_MODE"),
			Timeout:  10 * time.Second,
		})
		// Wire trust store CA pool for custom CA support
		if ts := loadTrustStoreCAs(ctx, pool); ts != nil {
			if cp, err := ts.CertPool(); err == nil {
				mailer.SetCAPool(cp)
				log.Printf("Trust store CA pool wired to email sender")
			}
		}
		authSvc.SetEmailSender(smtpMailer{sender: mailer})
		if os.Getenv("SMTP_USER") == "" {
			log.Printf("SMTP email sender configured without authentication: %s:%d", smtpHost, smtpPort)
		} else {
			log.Printf("SMTP email sender configured: %s:%d", smtpHost, smtpPort)
		}
	}

	// 7. Start session cleanup goroutine
	go startSessionCleanup(ctx, authSvc)

	// 7b. Initialize system config store (hot-reloadable via DB + Redis Pub/Sub)
	sysconfigStore := sysconfig.NewStore(pool, rdb)
	log.Printf("System config store initialized (hot-reload via Redis Pub/Sub)")

	// 8. Start HTTP server
	authSvc.SetBackupCodeService(backupCodeService)

	handler := server.New(authSvc)

	// Wire memory map repo for auth in-memory stores → PG
	authMM := server.NewAuthMemoryMapRepo(pool)
	if err := authMM.EnsureSchema(ctx); err != nil {
		log.Printf("Warning: auth memmap EnsureSchema failed: %v", err)
	}
	handler.SetMemMapRepo(authMM)
	handler.SetSysconfigStore(sysconfigStore)
	// Wire DB-backed WebAuthn credential store so passkeys persist across restarts.
	if pool != nil {
		handler.SetWebAuthnCredentialStore(repository.NewWebAuthnCredentialStore(pool))
		service.SetImpersonationRedis(rdb) // P0: persist impersonation tokens to survive restarts
		log.Println("WebAuthn: DB-backed credential store enabled")
	} else {
		log.Println("WebAuthn: WARNING no DB pool — credentials will not persist")
	}

	// CAE Phase 2: SessionRevocationManager + JTI Blocklist
	jtiBlocklist := ggidauth.NewJTIBlocklist(rdb)
	// (#19) Wire the blocklist into AuthService so self-logout immediately
	// invalidates the live access-token JTI (not just refresh + session row).
	authSvc.SetJTIBlocklist(jtiBlocklist)
	// (#27) Cross-store logout: also revoke oauth-native refresh tokens
	// (oidc_refresh_tokens) when presented to /auth/logout.
	authSvc.SetRevocationPool(pool)
	// Start JTI blocklist cleanup goroutine to evict expired entries.
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// (#498 R286 pattern, sa-50 R44) this loop had NO recover at all:
				// a panicking CleanupExpired would take down the whole auth
				// process. Recover per iteration and keep evicting.
				func() {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("JTI blocklist cleanup tick panicked (loop continues): %v", r)
						}
					}()
					jtiBlocklist.CleanupExpired(ctx)
				}()
			}
		}
	}()
	var revocationMgr *service.SessionRevocationManager
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" {
		if pub, err := audit.NewPublisher(ctx, natsURL); err == nil {
			revocationMgr = service.NewSessionRevocationManager(
				sessionRepo, refreshRepo, jtiBlocklist, rdb, pub,
			)
			log.Println("CAE: SessionRevocationManager initialized (with NATS audit)")
		} else {
			revocationMgr = service.NewSessionRevocationManager(
				sessionRepo, refreshRepo, jtiBlocklist, rdb, nil,
			)
			log.Printf("CAE: SessionRevocationManager initialized (NATS audit disabled: %v)", err)
		}
	} else {
		revocationMgr = service.NewSessionRevocationManager(
			sessionRepo, refreshRepo, jtiBlocklist, rdb, nil,
		)
		log.Println("CAE: SessionRevocationManager initialized (no NATS)")
	}
	handler.SetSessionRevocationManager(revocationMgr)

	// Break-glass DB-backed repository.
	breakGlassRepo := repository.NewBreakGlassRepository(pool)
	if err := breakGlassRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Break-glass schema ensure error (non-fatal): %v", err)
	}
	handler.SetBreakGlassRepo(breakGlassRepo)
	handler.SetSMSSender(service.NewSMSSenderFromEnv())

	// Auth method policy DB-backed repository (KB-073).
	authMethodPolicyRepo := repository.NewAuthMethodPolicyRepository(pool)
	if err := authMethodPolicyRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Auth method policy schema ensure error (non-fatal): %v", err)
	}
	handler.SetAuthMethodPolicyRepo(authMethodPolicyRepo)

	// Password deprecation config DB-backed repository (KB-074).
	passwordDeprecationRepo := repository.NewPasswordDeprecationRepository(pool)
	if err := passwordDeprecationRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Password deprecation schema ensure error (non-fatal): %v", err)
	}
	handler.SetPasswordDeprecationRepo(passwordDeprecationRepo)

	// Enrollment nudge DB-backed repository (KB-075).
	enrollmentNudgeRepo := repository.NewEnrollmentNudgeRepository(pool)
	if err := enrollmentNudgeRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Enrollment nudge schema ensure error (non-fatal): %v", err)
	}
	handler.SetEnrollmentNudgeRepo(enrollmentNudgeRepo)

	// AAGUID allowlist DB-backed repository (KB-078).
	aaguidRepo := repository.NewAAGUIDAllowlistRepository(pool)
	if err := aaguidRepo.EnsureSchema(ctx); err != nil {
		log.Printf("AAGUID allowlist schema ensure error (non-fatal): %v", err)
	}
	handler.SetAAGUIDAllowlistRepo(aaguidRepo)

	// TAP engine and policy (KB-076).
	tapEngine := tap.NewEngine(pool)
	if err := tapEngine.EnsureSchema(ctx); err != nil {
		log.Printf("TAP schema ensure error (non-fatal): %v", err)
	}
	handler.SetTAPEngine(tapEngine)
	tapPolicyRepo := repository.NewTAPPolicyRepository(pool)
	if err := tapPolicyRepo.EnsureSchema(ctx); err != nil {
		log.Printf("TAP policy schema ensure error (non-fatal): %v", err)
	}
	handler.SetTAPPolicyRepo(tapPolicyRepo)

	// Conditional access policy engine (KB-080).
	capRepo := repository.NewConditionalAccessRepository(pool)
	if err := capRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Conditional access schema ensure error (non-fatal): %v", err)
	}
	handler.SetConditionalAccessRepo(capRepo)

	// CAE (Continuous Access Evaluation) repo (KB-081).
	caeRepo := repository.NewCAERepository(pool)
	if err := caeRepo.EnsureSchema(ctx); err != nil {
		log.Printf("CAE schema ensure error (non-fatal): %v", err)
	}
	handler.SetCAERepo(caeRepo)

	// KB-347: Start CAE background scanner — evaluates active sessions
	// against Conditional Access Policies every 15 minutes.
	handler.StartCAEScanner(ctx, pool, 15*time.Minute)

	// JIT migration engine.
	migrationEng := server.NewJITMigrationEngine(pool)
	if err := migrationEng.EnsureSchema(ctx); err != nil {
		log.Printf("Migration schema ensure error (non-fatal): %v", err)
	}
	handler.SetMigrationEngine(migrationEng)

	// Attribute mapping repository for role/attribute mapping.
	attrMapRepo := server.NewAttributeMappingRepo(pool)
	if err := attrMapRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Attribute mapping schema ensure error (non-fatal): %v", err)
	}
	handler.SetAttrMapRepo(attrMapRepo)
	handler.SetPool(pool) // KB-365: for account linking queries
	handler.SetRedis(rdb) // For auth tickets (passkey passwordless login)

	// Sync system permissions to DB (version-controlled, immutable)
	rbacPool := rbac.NewPgxPool(pool)
	if err := rbac.EnsureSystemPermissions(ctx, rbacPool); err != nil {
		slog.Warn("System permission sync failed", "error", err)
	}

	// Delegation repository.
	delRepo := server.NewDelegationRepo(pool)
	if err := delRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Delegation schema ensure error (non-fatal): %v", err)
	}
	handler.SetDelegationRepo(delRepo)

	// Per-tenant registration configuration (KB-270).
	regConfigRepo := server.NewRegistrationConfigRepo(pool)
	if err := regConfigRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Registration config schema ensure error (non-fatal): %v", err)
	}
	handler.SetRegistrationConfigRepo(regConfigRepo)

	// Internal auth HMAC secrets for cross-service endpoints.
	internalSecret := os.Getenv("INTERNAL_AUTH_SECRET")
	internalPrevSecret := os.Getenv("INTERNAL_AUTH_PREV_SECRET")
	if internalSecret != "" {
		handler.SetInternalAuthSecret(internalSecret, internalPrevSecret)
		log.Println("CAE: Internal auth HMAC enabled for /internal/ endpoints")
	}

	// CAE Phase 3: Subscribe to ggid.session.revoke for ITDR → CAE linkage.
	// When the audit service detects a critical threat (e.g. brute_force),
	// it publishes a revocation event that this subscriber consumes.
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" && revocationMgr != nil {
		go startSessionRevokeSubscriber(ctx, natsURL, revocationMgr)
	}
	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	// (#233 R93 tranche 4) non-/internal/ surfaces require the reserved
	// gateway-relay signature; /internal/ keeps its InternalAuth gate.
	internalMW := middleware.RelayAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
		Whitelist:  []string{"/healthz", "/health", "/metrics", "/readyz"},
	})(middleware.InternalAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
	})(handler))

	httpServer := &http.Server{
		Addr:           cfg.Server.HTTP.Addr,
		MaxHeaderBytes: 1 << 20, // 1MB max headers
		// (#611 R37) fleet canon (org main.go:179): recovery must be the
		// outermost wrapper so relay/internal-auth gate panics are caught.
		// (#825 R49) RequestID (direct-connect correlation key) and
		// SecurityHeaders (oauth canon: HSTS/X-Frame-Options/CSP on the
		// direct face) join the chain.
		Handler: middleware.RequestID(middleware.PanicRecovery(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			internalMW.ServeHTTP(w, r)
		})))),
		ReadTimeout:  cfg.Server.HTTP.ReadTimeout,
		WriteTimeout: cfg.Server.HTTP.WriteTimeout,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("Auth Service listening on %s", cfg.Server.HTTP.Addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// 8b. Start gRPC server (optional, if GRPC_ADDR is set)
	// Uses same TLS-aware pattern as org/policy/audit/identity services.
	grpcAddr := os.Getenv("AUTH_GRPC_ADDR")
	if grpcAddr == "" {
		grpcAddr = ":50052"
	}
	// (#830 R49) ref written in this goroutine (:509/:531) and read by main
	// at shutdown (:559+) with no synchronization - data race per the Go
	// memory model; a stale nil skipped gRPC shutdown entirely. atomic for
	// the happens-before edge; the value is a *grpc.Server (never nil when
	// stored).
	var grpcServerRef atomic.Pointer[grpc.Server]
	go func() {
		lis, err := net.Listen("tcp", grpcAddr)
		if err != nil {
			log.Printf("Auth gRPC: failed to listen on %s: %v (continuing HTTP-only)", grpcAddr, err)
			return
		}

		grpcServer := grpc.NewServer(middleware.SecureGRPCOpts(mwSecret)...)
		grpcServerRef.Store(grpcServer)

		// TLS support: when GRPC_TLS_ENABLED=true, attempt TLS credentials.
		if os.Getenv("GRPC_TLS_ENABLED") == "true" {
			certFile := os.Getenv("GRPC_TLS_CERT")
			keyFile := os.Getenv("GRPC_TLS_KEY")
			if certFile != "" && keyFile != "" {
				creds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
				if err != nil {
					if os.Getenv("GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK") != "true" {
						log.Fatalf("GRPC_TLS_ENABLED but cert/key invalid: %v; refusing to start. Set GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK=true only in dev.", err)
					}
					log.Printf("Warning: GRPC_TLS_ENABLED but cert/key invalid: %v, falling back to plaintext (GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK=true)", err)
				} else {
					// Recreate server with TLS credentials.
					lis.Close()
					lis, err = net.Listen("tcp", grpcAddr)
					if err != nil {
						log.Printf("Auth gRPC: failed to re-listen on %s: %v", grpcAddr, err)
						return
					}
					grpcServer = grpc.NewServer(append(middleware.SecureGRPCOpts(mwSecret), grpc.Creds(creds))...)
					grpcServerRef.Store(grpcServer) // sync ref so GracefulStop targets the right server
					log.Printf("Auth gRPC: TLS enabled (cert=%s)", certFile)
				}
			}
		}

		authGRPCHandler := server.NewAuthGRPCHandler(authSvc)
		authGRPCHandler.RegisterGRPC(grpcServer)
		log.Printf("Auth gRPC server listening on %s", grpcAddr)
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("Auth gRPC server error: %v", err)
		}
	}()

	// 9. Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("shutting down Auth Service...")

	// Graceful shutdown: Execute sets draining flag (health checks → 503),
	// stops HTTP server, and closes DB pool in ordered sequence.
	shutdownMgr := shutdown.New(&shutdown.Resources{
		HTTPServer: httpServer,
		Pool:       pool,
	})

	// Graceful stop gRPC server first (allows in-flight requests to complete).
	if gs := grpcServerRef.Load(); gs != nil {
		// (#464 R259) bounded GracefulStop (oauth pattern; see audit cmd)
		// - a hung long-lived RPC would block shutdownMgr.Execute() forever.
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			gs.Stop()
		}
		log.Println("Auth gRPC server stopped")
	}

	// Execute ordered shutdown: sets IsShuttingDown=true, stops HTTP, closes pool.
	shutdownMgr.Execute()
	log.Println("Auth Service stopped")
}

// startSessionCleanup periodically removes expired sessions.
func startSessionCleanup(ctx context.Context, authSvc *service.AuthService) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			count, err := authSvc.CleanupExpired(ctx)
			if err != nil {
				log.Printf("session cleanup error: %v", err)
				continue
			}
			if count > 0 {
				log.Printf("cleaned up %d expired sessions", count)
			}
		}
	}
}

// init ensures configs directory exists for RSA key generation.
func init() {
	if err := os.MkdirAll("configs", 0o700); err != nil {
		panic(fmt.Sprintf("failed to create configs directory: %v", err))
	}
}

// smtpMailer adapts the repository's SMTP sender (pkg/email: STARTTLS or
// TLS, authentication, header assembly) to the three-string form the auth
// service mails with. The sender it replaces spoke plain unauthenticated
// SMTP only, which a submission server such as mail.ggid.dev refuses.
type smtpMailer struct {
	sender *email.SMTPSender
}

func (m smtpMailer) Send(ctx context.Context, to, subject, body string) error {
	return m.sender.Send(ctx, &email.Message{To: []string{to}, Subject: subject, TextBody: body})
}

// initKeyProvider creates a crypto.KeyProvider from auth service JWT config.
// GGID_KEY_PROVIDER selects "local" (default) or "pkcs11"; PKCS#11 env vars are read by the provider.
func initKeyProvider(ctx context.Context, jwtCfg conf.JWTConfig) (crypto.KeyProvider, error) {
	providerType := os.Getenv("GGID_KEY_PROVIDER")
	if providerType == "" {
		providerType = "local"
	}

	if providerType == "local" {
		if err := ensureLocalKeyPair(jwtCfg.PrivateKeyPath, jwtCfg.PublicKeyPath); err != nil {
			return nil, fmt.Errorf("ensure local key pair: %w", err)
		}
	}

	return crypto.NewKeyProvider(ctx, crypto.KeyProviderConfig{
		Provider: providerType,
		Local: crypto.LocalKeyProviderConfig{
			PrivateKeyPath: jwtCfg.PrivateKeyPath,
			PublicKeyPath:  jwtCfg.PublicKeyPath,
		},
	})
}

// ensureLocalKeyPair validates that the configured RSA key pair exists and is
// parseable. If the key file is missing, it generates a new pair ONLY in
// development (when GGID_DEV_MODE=true). In production, missing keys are a
// fatal error — keys must be injected via Kubernetes secrets.
func ensureLocalKeyPair(privateKeyPath, publicKeyPath string) error {
	// Check if private key exists.
	privInfo, err := os.Stat(privateKeyPath)
	if err == nil {
		// File exists — validate it can be parsed as an RSA key.
		if vErr := validateRSAKeyPair(privateKeyPath, publicKeyPath); vErr != nil {
			log.Printf("[ERROR] RSA key pair at %s exists but is invalid: %v", privateKeyPath, vErr)
			return fmt.Errorf("invalid RSA key pair (keys exist but cannot be parsed — check secret mount): %w", vErr)
		}
		return nil // keys exist and are valid
	}

	// Key file missing.
	if os.Getenv("GGID_DEV_MODE") != "true" {
		return fmt.Errorf("RSA private key not found at %s — inject via secret mount (do not auto-generate in production)", privateKeyPath)
	}

	// Dev mode: generate key pair for local development only.
	log.Printf("[DEV] Generating RSA key pair for local development: %s + %s", privateKeyPath, publicKeyPath)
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
	_ = privInfo // silence unused
	return nil
}

// validateRSAKeyPair reads and parses the key files to ensure they are valid
// RSA keys that can be used for JWT signing/verification.
func validateRSAKeyPair(privateKeyPath, publicKeyPath string) error {
	// Validate private key.
	privPEM, err := os.ReadFile(privateKeyPath)
	if err != nil {
		return fmt.Errorf("read private key: %w", err)
	}
	block, _ := pem.Decode(privPEM)
	if block == nil {
		return fmt.Errorf("private key is not valid PEM")
	}
	priv, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		priv, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return fmt.Errorf("private key is neither PKCS8 nor PKCS1: %w", err)
		}
	}
	if _, ok := priv.(*rsa.PrivateKey); !ok {
		return fmt.Errorf("private key is not RSA")
	}

	// Validate public key (if it exists).
	if _, err := os.Stat(publicKeyPath); err == nil {
		pubPEM, err := os.ReadFile(publicKeyPath)
		if err != nil {
			return fmt.Errorf("read public key: %w", err)
		}
		pubBlock, _ := pem.Decode(pubPEM)
		if pubBlock == nil {
			return fmt.Errorf("public key is not valid PEM")
		}
		pubKey, err := x509.ParsePKIXPublicKey(pubBlock.Bytes)
		if err != nil {
			// Try PKCS1 public key.
			if _, perr := x509.ParsePKCS1PublicKey(pubBlock.Bytes); perr != nil {
				return fmt.Errorf("public key is not parseable (PKIX or PKCS1): %w", err)
			}
			return nil // PKCS1 public key is valid
		}
		if _, ok := pubKey.(*rsa.PublicKey); !ok {
			return fmt.Errorf("public key is not RSA")
		}
	}

	return nil
}

// loadTrustStoreCAs loads trusted CA certificates from the database into a truststore.MemoryStore.
// Returns nil if no CAs are found (non-fatal — services start without custom CAs).
func loadTrustStoreCAs(ctx context.Context, pool *pgxpool.Pool) *truststore.MemoryStore {
	if pool == nil {
		return nil
	}
	ts := truststore.NewMemoryStore()
	rows, err := pool.Query(ctx, "SELECT name, pem_data FROM trusted_ca_certs")
	if err != nil {
		log.Printf("Trust store: failed to query CAs (non-fatal): %v", err)
		return nil
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var name, pemData string
		if err := rows.Scan(&name, &pemData); err != nil {
			// (#872 R70) a silently skipped CA thins the mTLS trust chain.
			log.Printf("Trust store: failed to read CA row: %v", err)
			continue
		}
		if _, err := ts.AddCA(name, pemData, "system"); err != nil {
			log.Printf("Trust store: failed to add CA %s: %v", name, err)
			continue
		}
		count++
	}
	if err := rows.Err(); err != nil {
		// (#872 R70) iteration break must not silently thin the trust chain.
		log.Printf("Trust store: CA iteration failed: %v", err)
	}
	if count == 0 {
		return nil
	}
	log.Printf("Trust store: %d CA(s) loaded", count)
	return ts
}

// sessionRevokeMessage is the NATS message format for ggid.session.revoke.
type sessionRevokeMessage struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Reason   string `json:"reason"`
}

// startSessionRevokeSubscriber subscribes to the ggid.session.revoke NATS subject.
// When a message arrives (e.g. from the ITDR detection engine on a critical threat),
// it calls SessionRevocationManager.RevokeUser to invalidate all sessions, JTIs, and refresh tokens.
//
// This is the ITDR → CAE linkage (Phase 3): detection → NATS → auth → gateway 401.
func startSessionRevokeSubscriber(ctx context.Context, natsURL string, mgr *service.SessionRevocationManager) {
	nc, err := nats.Connect(natsURL,
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
	)
	if err != nil {
		log.Printf("CAE: failed to connect to NATS for session.revoke subscriber: %v", err)
		return
	}
	defer nc.Close()

	sub, err := nc.Subscribe("ggid.session.revoke", func(msg *nats.Msg) {
		// SECURITY: recover from panics to prevent permanently breaking
		// the NATS subscription. Without recover, a panic in mgr.RevokeUser
		// kills the subscriber goroutine and blocks all future revocations.
		defer func() {
			if r := recover(); r != nil {
				log.Printf("CAE: panic in session.revoke subscriber: %v", r)
			}
		}()
		var req sessionRevokeMessage
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			log.Printf("CAE: failed to decode session.revoke message: %v", err)
			return
		}

		tenantID, err := uuid.Parse(req.TenantID)
		if err != nil {
			log.Printf("CAE: invalid tenant_id in session.revoke: %s", req.TenantID)
			return
		}
		userID, err := uuid.Parse(req.UserID)
		if err != nil {
			log.Printf("CAE: invalid user_id in session.revoke: %s", req.UserID)
			return
		}

		if req.Reason == "" {
			req.Reason = "itdr_detection"
		}

		log.Printf("CAE: received session.revoke for user %s (reason: %s)", req.UserID, req.Reason)
		result, err := mgr.RevokeUser(ctx, tenantID, userID, req.Reason)
		if err != nil {
			log.Printf("CAE: session.revoke failed for user %s: %v", req.UserID, err)
			return
		}
		log.Printf("CAE: session.revoke completed for user %s: %d sessions, %d JTIs blocked",
			req.UserID, result.SessionsRevoked, result.JTIsBlocked)
	})
	if err != nil {
		log.Printf("CAE: failed to subscribe to ggid.session.revoke: %v", err)
		return
	}

	log.Println("CAE: subscribed to ggid.session.revoke (ITDR → CAE linkage active)")

	<-ctx.Done()
	_ = sub.Unsubscribe()
	log.Println("CAE: session.revoke subscriber stopped")
}
