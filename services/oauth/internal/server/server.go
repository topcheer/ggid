// Package server wires up and runs the OAuth/OIDC HTTP server.
package server

import (
	"bytes"
	"compress/flate"
	"context"
	stdcrypto "crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"

	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	"math/big"
	"mime"
	"net"

	"google.golang.org/grpc"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/crypto"
	pkgerros "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/saml"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/oauth/internal/conf"
	"github.com/ggid/ggid/services/oauth/internal/consent"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/rls"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

// Server encapsulates the OAuth HTTP server.
type Server struct {
	cfg        *conf.Config
	httpSrv    *http.Server
	grpcSrv    *grpc.Server // (#236 R94) stopped on shutdown; previously leaked until process exit
	grpcLis    net.Listener
	oauthSvc   *service.OAuthService
	pool       *pgxpool.Pool
	stopTicker func()
	rotatingKP *service.RotatingKeyProvider
	auditPub   *audit.Publisher
	mapRepo    *oauthMapRepo
}

func (s *Server) SetMapRepo(repo *oauthMapRepo) {
	s.mapRepo = repo
}

// keyProvider implements pkg/crypto.KeyProvider by loading RSA keys from disk.
type keyProvider struct {
	priv *rsa.PrivateKey
	pub  *rsa.PublicKey
	kid  string
}

func (kp *keyProvider) Metadata() crypto.KeyMetadata {
	return crypto.KeyMetadata{
		KeyID:     kp.kid,
		Algorithm: crypto.RS256,
		Use:       "sig",
	}
}
func (kp *keyProvider) Public() stdcrypto.PublicKey { return kp.pub }
func (kp *keyProvider) Signer() stdcrypto.Signer    { return kp.priv }
func (kp *keyProvider) Close() error                { return nil }

// New constructs and wires up the OAuth server using a local key provider by default.
func New(cfg *conf.Config) (*Server, error) {
	// Load or create RSA keys -- shares same paths as Auth Service.
	kp, err := loadOrCreateKeyProvider(cfg.PrivateKeyPath, cfg.PublicKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load keys: %w", err)
	}
	log.Printf("OAuth key loaded (kid=%s)", kp.Metadata().KeyID)

	return NewWithKeyProvider(cfg, kp)
}

// NewWithKeyProvider constructs and wires up the OAuth server using the supplied KeyProvider.
func NewWithKeyProvider(cfg *conf.Config, kp crypto.KeyProvider) (*Server, error) {
	ctx := context.Background()

	var rotatingKP *service.RotatingKeyProvider
	stopTicker := func() {}

	// Wrap local RSA keys in a RotatingKeyProvider for automatic rotation.
	// HSM/KMS providers cannot be rotated in-process, so use them directly.
	if rsaPriv, ok := kp.Signer().(*rsa.PrivateKey); ok {
		rotatingKP = service.NewRotatingKeyProvider(rsaPriv, 24*time.Hour)

		// Auto-rotation: check key age every hour, rotate if older than maxAge.
		// JWT_KEY_ROTATION_DAYS configures the max key age (default: 90 days).
		rotationDays := 90
		if d := os.Getenv("JWT_KEY_ROTATION_DAYS"); d != "" {
			if parsed, err := strconv.Atoi(d); err == nil && parsed > 0 {
				rotationDays = parsed
			}
		}
		maxAge := time.Duration(rotationDays) * 24 * time.Hour
		checkInterval := 1 * time.Hour

		stopTicker = rotatingKP.StartAutoRotation(checkInterval, maxAge, func(oldKid, newKid string) {
			slog.Info("JWT key auto-rotated (audit)",
				"event", "key.rotated",
				"key_type", "jwt_signing",
				"old_kid", oldKid,
				"new_kid", newKid,
				"rotation_days", rotationDays,
			)
		})
		log.Printf("OAuth auto key rotation enabled (max age %dd, check every 1h, 24h grace period)", rotationDays)
		kp = rotatingKP
	} else {
		log.Printf("OAuth key provider is not a local RSA key; rotation disabled")
	}

	var (
		clientRepo repository.ClientRepository
		codeRepo   repository.AuthorizationCodeRepository
		tokenRepo  repository.IDTokenRepository
		pool       *pgxpool.Pool
	)

	if cfg.Database.URL != "" {
		poolCfg, err := pgxpool.ParseConfig(cfg.Database.URL)
		if err == nil {
			if cfg.Database.MaxConns > 0 {
				poolCfg.MaxConns = cfg.Database.MaxConns
			}
			if cfg.Database.MinConns > 0 {
				poolCfg.MinConns = cfg.Database.MinConns
			}
			rls.ApplyRLSHooks(poolCfg)
			p, err := pgxpool.NewWithConfig(ctx, poolCfg)
			if err == nil && p.Ping(ctx) == nil {
				pool = p
				clientRepo = repository.NewPGClientRepository(pool)
				codeRepo = repository.NewPGAuthorizationCodeRepository(pool)
				tokenRepo = repository.NewPGIDTokenRepository(pool)
				// Initialize persistent stores (PG-first, in-memory fallback).
				// (#940 R52) five dead adapters removed here (par/dpop/delegation/
				// review/scopeLifecycle): assigned but never read anywhere - the
				// real persistence flows through the service layer and mapRepoVar.
				brandingAdapterVar = newBrandingAdapter(pool)
				// Initialize map repo for remaining in-memory stores.
				mapRepoVar = newOAuthMapRepo(pool)
				consentHistoryPool = pool
				// Remembered consent: /oauth/authorize consults the migration-owned
				// consent_records grant (purpose oauth_authorize) before asking
				// again. EnsureSchema runs no DDL once that table exists (it does
				// in every migrated environment) and mirrors migration 029 only
				// on a database without it; a failure just logs and degrades to
				// "always ask for consent".
				consentStoreVar = service.NewPGConsentStore(pool)
				if err := consentStoreVar.EnsureSchema(ctx); err != nil {
					log.Printf("warning: oauth consent store schema error: %v", err)
				}
				if err := mapRepoVar.EnsureSchema(ctx); err != nil {
					log.Printf("warning: oauth map repo schema error: %v", err)
				}
				log.Printf("OAuth database connected")
			} else if err != nil {
				log.Printf("warning: failed to connect database: %v (running without DB)", err)
			} else {
				log.Printf("warning: database ping failed (running without DB)")
				p.Close()
			}
		}
	}

	// Fallback to in-memory repos when DB is not connected.
	if clientRepo == nil {
		log.Printf("OAuth: using in-memory client repository (no DB)")
		clientRepo = repository.NewMemoryClientRepository()
	}
	if codeRepo == nil {
		codeRepo = repository.NewMemoryCodeRepository()
	}
	if tokenRepo == nil {
		tokenRepo = repository.NewMemoryIDTokenRepository()
	}

	// Create the OAuth service with rotating key provider.
	oauthSvc := service.NewOAuthService(clientRepo, codeRepo, tokenRepo, kp, cfg.Issuer)
	// (#591 F1 R31) configurable access-token lifetime - keeps oauth grants
	// aligned with auth's access_token_ttl instead of a hardcoded 15m fork.
	oauthSvc.SetAccessTokenTTL(cfg.AccessTokenTTL)
	// The password grant applies the same email-verification rule as the
	// auth service's own password login.
	oauthSvc.SetRequireEmailVerification(cfg.RequireEmailVerification)

	// Inject DB pool for user profile queries (access token claims).
	if pool != nil {
		oauthSvc.SetPool(pool)
		// Task-E: PG-backed refresh-token family registry (RFC 6749 §10.4).
		familyStore := repository.NewPGTokenFamilyStore(pool)
		if err := familyStore.EnsureSchema(ctx); err != nil {
			log.Printf("warning: token family schema error: %v", err)
		}
		oauthSvc.SetTokenFamilyStore(familyStore)
	}

	// Initialize Redis client for refresh token lookup (shared with Auth service).
	// REDIS_URL takes precedence; fall back to REDIS_ADDR (+ optional REDIS_PASSWORD)
	// so deployments that only set REDIS_ADDR (e.g. K3s Helm values) still get a
	// working Redis client -- required for auth_ticket verification, refresh token
	// lookup, and consent replay prevention.
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		if addr := os.Getenv("REDIS_ADDR"); addr != "" {
			redisURL = "redis://" + addr
		}
	}
	if redisURL != "" {
		opts, err := redis.ParseURL(redisURL)
		if err == nil {
			if pw := os.Getenv("REDIS_PASSWORD"); pw != "" && opts.Password == "" {
				opts.Password = pw
			}
			// SECURITY (P0-4): explicit pool sizing to prevent connection
			// exhaustion under load. Default go-redis pool is 10*GOMAXPROCS
			// with 0 min idle -- can starve under burst.
			opts.PoolSize = 20
			opts.MinIdleConns = 5
			opts.MaxRetries = 3
			opts.DialTimeout = 5 * time.Second
			opts.ReadTimeout = 3 * time.Second
			opts.WriteTimeout = 3 * time.Second
			opts.PoolTimeout = 4 * time.Second
			opts.TLSConfig = redisTLSConfig()
			rdb := redis.NewClient(opts)
			if err := rdb.Ping(ctx).Err(); err == nil {
				oauthSvc.SetRedisClient(&redisAdapter{rdb: rdb})
				oauthSvc.SetJTIRegistry(rdb) // raw client: per-session jti registry (S2-2)
				consentRdb = rdb             // package-level for cross-instance consent token replay prevention
				log.Printf("OAuth Redis connected for refresh token lookup")
			} else {
				log.Printf("warning: Redis ping failed: %v (refresh token fallback disabled)", err)
			}
		} else {
			log.Printf("warning: invalid REDIS_URL: %v", err)
		}
	}

	// Initialize audit publisher before building handler so it's available in routes.
	var auditPub *audit.Publisher
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" {
		if pub, err := audit.NewPublisher(context.Background(), natsURL); err == nil {
			auditPub = pub
			log.Printf("OAuth: audit publisher connected to NATS")
		} else {
			log.Printf("OAuth: audit publisher disabled (%v)", err)
		}
	}

	// Build HTTP handler.
	trustValidator := NewTrustChainValidator(pool)
	handler := buildHandler(oauthSvc, cfg, rotatingKP, auditPub, trustValidator, pool)

	// (#326 R140) panic recovery now comes from the standard
	// pkg/middleware chain (outermost, below): the hand-rolled recover
	// logged only the panic value (no stack/method/path/request-id), wrote
	// headers unconditionally even on already-streamed responses (SSE
	// /token-events), and sat INSIDE RelayAuth/InternalAuth so panics in
	// those middlewares were not recovered at all.
	wrappedHandler := handler

	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	// (#233 R93 tranche 5 / #R99 F2) InternalAuthPathOnly was a permanent
	// no-op here (zero /internal/ routes). Direct port access with forged
	// X-Scopes/X-User-ID headers bypassed every admin gate (fapi config,
	// client management). Require the gateway relay signature like the other
	// services (#233). Whitelist: health/metrics + the OIDC/SAML protocol
	// endpoints that envoy/nginx legitimately front DIRECTLY to this service
	// (deploy/envoy/ggid-envoy.yaml routes /oauth here without the gateway);
	// admin surfaces live under /api/v1/oauth/* and stay relay-gated.
	protectedHandler := middleware.RelayAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
		Whitelist:  oauthRelayWhitelist,
	})(middleware.InternalAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
	})(wrappedHandler))

	httpSrv := &http.Server{
		Addr:           cfg.HTTP.Addr,
		MaxHeaderBytes: 1 << 20, // 1MB max headers
		// (#796 R35) the R321 strip layer is REMOVED: it sat OUTSIDE RelayAuthPathOnly
		// and deleted X-User-ID unconditionally on whitelisted prefixes,
		// short-circuiting the R148/R149 relay-signature semantics that keep
		// gateway-verified identity headers for the header-only consent
		// approve path - every consent approve minted an empty-user token and
		// the authorize re-check bounced it (consent loop). The inner
		// RelayAuthPathOnly already strips forged headers when the relay
		// signature is absent/invalid (#337 R148/#563 semantics preserved).
		Handler: middleware.RequestID(middleware.PanicRecovery(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			// (#338 R148) the login/consent HTML pages are renderable on the
			// direct port - deny framing outright (clickjacking of the IdP
			// credential/consent submission) beyond SecurityHeaders' DENY.
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			protectedHandler.ServeHTTP(w, r)
		})))),
		// (#810 R42) OAuth has a REAL long-lived SSE stream
		// (/api/v1/oauth/token-events/stream, token_events.go). A 30s
		// WriteTimeout killed every stream 30s in, and worse: the deadline
		// expiring does NOT cancel the request context, so the handler kept
		// spinning with every write silently failing while holding a tokenSubs
		// slot. audit solved the same problem with a 10-minute bound (#507
		// R294: "a short WriteTimeout would kill live streams; EventSource
		// clients auto-reconnect when this fires"). Same treatment here.
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 10 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}

	// Initialize OAuth map repo for in-memory stores migration.
	var mapRepo *oauthMapRepo
	if pool != nil {
		mapRepo = newOAuthMapRepo(pool)
		if err := mapRepo.EnsureSchema(ctx); err != nil {
			log.Printf("warning: oauth map repo schema error: %v", err)
		}
	}

	return &Server{cfg: cfg, httpSrv: httpSrv, oauthSvc: oauthSvc, pool: pool, stopTicker: stopTicker, rotatingKP: rotatingKP, auditPub: auditPub, mapRepo: mapRepo}, nil
}

// Run starts the server and blocks until ctx is cancelled.
// redisTLSConfig returns a TLS config for Redis when REDIS_TLS=true.
func redisTLSConfig() *tls.Config {
	if os.Getenv("REDIS_TLS") != "true" {
		return nil
	}
	skipVerify := os.Getenv("REDIS_TLS_SKIP_VERIFY") == "true"
	if skipVerify && os.Getenv("GGID_ENV") != "test" && os.Getenv("GGID_ENV") != "dev" {
		skipVerify = false
	}
	return &tls.Config{
		InsecureSkipVerify: skipVerify,
		MinVersion:         tls.VersionTLS12,
	}
}

func (s *Server) Run(ctx context.Context) error {
	lis, err := net.Listen("tcp", s.cfg.HTTP.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	errCh := make(chan error, 2)
	go func() {
		log.Printf("OAuth/OIDC server listening on %s", s.cfg.HTTP.Addr)
		if err := s.httpSrv.Serve(lis); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("http serve: %w", err)
		}
	}()

	// Start gRPC server if address is configured.
	if grpcAddr := os.Getenv("OAUTH_GRPC_ADDR"); grpcAddr != "" {
		gsrv, glis, gerr := s.startGRPCServer(grpcAddr)
		s.grpcSrv, s.grpcLis = gsrv, glis
		if gerr != nil {
			log.Printf("OAuth gRPC: failed to start on %s: %v (continuing HTTP-only)", grpcAddr, gerr)
		}
	}

	select {
	case <-ctx.Done():
		log.Printf("OAuth server shutting down...")
		if s.stopTicker != nil {
			s.stopTicker()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutdownCtx)
		// (#236 R94) stop the gRPC server BEFORE closing the pool it
		// serves from - previously the Serve goroutine and listener leaked
		// until process exit, serving against a closed pool (all-in-one
		// shape sets OAUTH_GRPC_ADDR).
		if s.grpcSrv != nil {
			done := make(chan struct{})
			go func() { s.grpcSrv.GracefulStop(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				s.grpcSrv.Stop()
			}
		}
		if s.grpcLis != nil {
			_ = s.grpcLis.Close()
		}
		if s.pool != nil {
			s.pool.Close()
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// buildHandler creates the HTTP mux with all OAuth/OIDC endpoints.
// consentListSQL is the pinned consent/list query (#53 R27 regression):
// tenant filter (incl. legacy uuid.Nil merge), user_id::text cast, and
// LIMIT 200 are asserted by consent_store_wiring_test.go.
const consentListSQL = `
	SELECT client_id, scopes, granted_at, expires_at, status
	FROM consent_records
	WHERE (tenant_id=$1 OR tenant_id='00000000-0000-0000-0000-000000000000') AND user_id=$2::text
	ORDER BY granted_at DESC LIMIT 200`

// clientNotFound reports whether err is the typed not-found error
// (pkg/errors AsGGIDError unwraps chains via errors.As).
func clientNotFound(err error) bool {
	ggErr, ok := pkgerros.AsGGIDError(err)
	return ok && ggErr.Code == pkgerros.ErrNotFound
}

// tokenErrorKind classifies token-issuance failures for the RFC 6749 §5.2
// error response and the user.login audit trail.
type tokenErrorKind int

const (
	// tokenErrBusiness: bad user credentials / MFA step -> 400
	// (invalid_grant or the mfa_required payload console+SDK detect);
	// the ONLY kind audited as user.login failure.
	tokenErrBusiness tokenErrorKind = iota
	// tokenErrClient: RFC 6749 §5.2 client auth failure -> 401
	// invalid_client; not a user event.
	tokenErrClient
	// tokenErrInfra: DB outage / pool exhaustion / anything unclassified
	// -> 500 server_error + slog.Error. Never "authentication failed"
	// (R485 sa-56 F1): infra storms used to be audited as user.login
	// failures, feeding brute-force detection false positives.
	tokenErrInfra
)

// classifyTokenError maps a token issuance error to its HTTP response and
// audit kind. Typed pkg/errors codes decide; raw errors fail safe as infra.
// Message matching is kept ONLY for the console/SDK payload contracts
// (mfa_required) and the legacy client-auth wordings.
func classifyTokenError(err error) (tokenErrorKind, int, map[string]string) {
	// (R485 sa-61 follow-up) CIBA polling errors carry their own RFC 9126
	// code - surface it verbatim (400), never as server_error: a 500 makes
	// polling clients abort the loop instead of retrying pending.
	var cibaErr *service.CIBAError
	if errors.As(err, &cibaErr) {
		return tokenErrBusiness, http.StatusBadRequest, map[string]string{
			"error":             cibaErr.Err,
			"error_description": cibaErr.Desc,
		}
	}
	// A right password for an account whose email is not verified yet. The
	// answer names the step, where "authentication failed" would send the
	// person back to the password box.
	if errors.Is(err, service.ErrEmailVerificationRequired) {
		return tokenErrBusiness, http.StatusBadRequest, map[string]string{
			"error":                       "invalid_grant",
			"error_description":           "email verification required",
			"email_verification_required": "true",
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "mfa_required") || strings.Contains(msg, "mfa required") {
		return tokenErrBusiness, http.StatusBadRequest, map[string]string{
			"error":             "mfa_required",
			"error_description": "multi-factor authentication is required",
		}
	}
	if strings.Contains(msg, "client authentication") || strings.Contains(msg, "client not found") || strings.Contains(msg, "invalid client credentials") {
		return tokenErrClient, http.StatusUnauthorized, map[string]string{
			"error":             "invalid_client",
			"error_description": "client authentication failed",
		}
	}
	if ggErr, ok := pkgerros.AsGGIDError(err); ok {
		// (R485 sa-61 follow-up) faithful old-behavior mapping for typed
		// errors: only ErrInternal is infra. InvalidArgument (param
		// validation), PermissionDenied ("client is disabled"), NotFound
		// etc. are client-shaped 4xx - the first cut of this classifier
		// flipped ~30 such sites to 500.
		if ggErr.Code != pkgerros.ErrInternal {
			return tokenErrBusiness, http.StatusBadRequest, map[string]string{
				"error":             "invalid_grant",
				"error_description": "authentication failed",
			}
		}
	}
	// ErrInternal typed errors AND raw errors (pgx "sorry, too many
	// clients already", "context deadline exceeded", ...) are infra-shaped.
	return tokenErrInfra, http.StatusInternalServerError, map[string]string{"error": "server_error"}
}

func buildHandler(oauthSvc *service.OAuthService, cfg *conf.Config, rotatingKP *service.RotatingKeyProvider, auditPub *audit.Publisher, trustValidator *TrustChainValidator, pool *pgxpool.Pool) http.Handler {
	// (#953 R57) resolve the SAML IdP signing material once per handler
	// (process), not per request.
	samlIdP := cachedSAMLIdP(cfg, pool)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())

	// OIDC Discovery (both prefixed and non-prefixed for gateway compatibility)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		config := oauthSvc.GetDiscoveryConfig()
		overrideDiscoveryIssuer(config, r)
		writeJSON(w, http.StatusOK, config)
	})
	// RFC 8414: OAuth 2.0 Authorization Server Metadata
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		config := oauthSvc.GetDiscoveryConfig()
		overrideDiscoveryIssuer(config, r)
		writeJSON(w, http.StatusOK, config)
	})
	mux.HandleFunc("/api/v1/oauth/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		config := oauthSvc.GetDiscoveryConfig()
		overrideDiscoveryIssuer(config, r)
		writeJSON(w, http.StatusOK, config)
	})

	// JWKS (both prefixed and non-prefixed for gateway compatibility)
	mux.HandleFunc("/oauth/jwks", func(w http.ResponseWriter, r *http.Request) {
		jwks := oauthSvc.GetJWKS()
		writeJSON(w, http.StatusOK, jwks)
	})
	mux.HandleFunc("/api/v1/oauth/jwks", func(w http.ResponseWriter, r *http.Request) {
		jwks := oauthSvc.GetJWKS()
		writeJSON(w, http.StatusOK, jwks)
	})
	// RFC 8628 / OIDC standard JWKS path for direct-connect SDK compatibility
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		jwks := oauthSvc.GetJWKS()
		writeJSON(w, http.StatusOK, jwks)
	})

	// Prefixed aliases for gateway: re-dispatch to non-prefixed handlers
	mux.HandleFunc("/api/v1/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/oauth/authorize"
		mux.ServeHTTP(w, r2)
	})
	mux.HandleFunc("/api/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/oauth/token"
		mux.ServeHTTP(w, r2)
	})
	// RFC 8693 token exchange (downscope) -- registered with auth + scope subset validation.
	mux.HandleFunc("/api/v1/oauth/token/downscope", handleTokenDownscope(oauthSvc))
	mux.HandleFunc("/api/v1/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/oauth/userinfo"
		mux.ServeHTTP(w, r2)
	})

	// Authorize endpoint (GET/POST -- creates auth code, redirects)
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}

		clientID := r.URL.Query().Get("client_id")
		redirectURI := r.URL.Query().Get("redirect_uri")
		responseType := r.URL.Query().Get("response_type")
		state := r.URL.Query().Get("state")
		scopeParam := r.URL.Query().Get("scope")
		nonce := r.URL.Query().Get("nonce")
		codeChallenge := r.URL.Query().Get("code_challenge")
		codeChallengeMethod := r.URL.Query().Get("code_challenge_method")
		acrValues := r.URL.Query().Get("acr_values") // NIST 800-63-3 requested AAL level
		requestURI := r.URL.Query().Get("request_uri")
		promptParam := r.URL.Query().Get("prompt") // OIDC Core §3.1.2.1; only "consent" is honoured

		// SECURITY (R228): consume PAR (RFC 9126) before validating required
		// params -- pushed params (redirect_uri/scope/state/nonce) are stored
		// server-side and must override any client-supplied query values.
		// ValidateAuthorizationRequest resolves the request_uri (single-use,
		// expired entries rejected) and returns the pushed claims.
		if requestURI != "" {
			parClaims, err := oauthSvc.ValidateAuthorizationRequest(r.Context(), clientID, r.URL.Query().Get("request"), requestURI)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request_uri", "error_description": "pushed authorization request validation failed"})
				return
			}
			if parClaims != nil {
				// RFC 9126 §3: the pushed params belong to a specific client --
				// ValidateAuthorizationRequest does not compare iss to clientID
				// for the request_uri branch; enforce it here.
				if iss, _ := parClaims["iss"].(string); iss != "" && iss != clientID {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request_uri", "error_description": "request_uri belongs to a different client"})
					return
				}
				if v, _ := parClaims["redirect_uri"].(string); v != "" {
					redirectURI = v
				}
				if v, _ := parClaims["response_type"].(string); v != "" {
					responseType = v
				}
				if v, _ := parClaims["scope"].(string); v != "" {
					scopeParam = v
				}
				if v, _ := parClaims["state"].(string); v != "" {
					state = v
				}
				if v, _ := parClaims["nonce"].(string); v != "" {
					nonce = v
				}
				// PKCE params can also be pushed via PAR (RFC 9126 §4.4) --
				// without this, public clients pushing PKCE lose the binding
				// and are rejected, while confidential clients could get a
				// code without PKCE. (sa-14 finding, R228 follow-up)
				if v, _ := parClaims["code_challenge"].(string); v != "" {
					codeChallenge = v
				}
				if v, _ := parClaims["code_challenge_method"].(string); v != "" {
					codeChallengeMethod = v
				}
				// prompt can be pushed too (RFC 9126 §3): honour a pushed
				// prompt=consent so a forced re-consent cannot be lost on the way.
				if v, _ := parClaims["prompt"].(string); v != "" {
					promptParam = v
				}
			}
		}

		if clientID == "" || redirectURI == "" || responseType == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "client_id, redirect_uri, and response_type are required"})
			return
		}

		if responseType != "code" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_response_type"})
			return
		}

		// Validate S256 method is used when challenge is provided (OAuth 2.1: S256 only).
		if codeChallenge != "" && codeChallengeMethod != "" && codeChallengeMethod != "S256" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":             "invalid_request",
				"error_description": "unsupported code_challenge_method: only S256 is supported",
			})
			return
		}

		// Inject tenant context from gateway-verified header (public endpoint).
		// SECURITY (R30 P1-2): header-only -- no query param fallback that lets
		// M2M tokens specify arbitrary tenant.
		tenantIDStr := r.Header.Get("X-Tenant-ID")

		// If tenant_id not provided, try to resolve from the OAuth client's tenant.
		// This is critical for MCP clients (RFC 9728 DCR flow) that don't send tenant_id.
		if tenantIDStr == "" {
			if resolvedTID, err := oauthSvc.ResolveClientTenant(r.Context(), clientID); err == nil {
				tenantIDStr = resolvedTID.String()
			}
		}

		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "valid X-Tenant-ID header required"})
			return
		}

		// Federation TrustChainValidator: reject untrusted OIDC federation clients.
		if trustValidator != nil {
			if err := trustValidator.ValidateOIDCClient(r.Context(), tenantIDStr, clientID); err != nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "untrusted_federation_client", "detail": "validation failed"})
				return
			}
		}

		// SECURITY: Early redirect_uri validation -- verify the redirect_uri is registered
		// for this client BEFORE rendering the login page.
		authCtx := tenant.WithContext(r.Context(), &tenant.Context{TenantID: tenantID, IsolationLevel: tenant.IsolationShared})
		earlyClient, earlyErr := oauthSvc.GetClient(authCtx, clientID)
		if earlyErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client", "error_description": "client not found"})
			return
		}
		if !earlyClient.ValidateRedirectURI(redirectURI) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "redirect_uri not registered for this client"})
			return
		}

		// PKCE enforcement: mandatory when RequirePKCE is enabled OR the
		// client is public (no client_secret). RFC 7636 §4 and OAuth 2.1
		// require PKCE for all authorization code flows.
		isPublicClient := !earlyClient.IsConfidential()
		if (cfg.RequirePKCE || isPublicClient) && codeChallenge == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":             "invalid_request",
				"error_description": "PKCE is required: code_challenge parameter is mandatory",
			})
			return
		}

		// The user must be authenticated via the gateway's X-User-ID header
		// (set from verified JWT), or via a verified auth_ticket (passwordless).
		// SECURITY: Do NOT accept raw user_id query parameter -- it allows
		// authentication bypass by injecting any user's UUID.
		userIDStr := r.Header.Get("X-User-ID")
		// Check for auth_ticket (passwordless verification)
		if userIDStr == "" {
			if ticket := r.URL.Query().Get("auth_ticket"); ticket != "" {
				verifiedUserID, ticketTenantID, ticketErr := oauthSvc.VerifyAuthTicket(r.Context(), ticket)
				if ticketErr == nil && verifiedUserID != uuid.Nil {
					// SECURITY: verify ticket's tenant matches the request tenant
					// to prevent cross-tenant token issuance.
					if ticketTenantID != tenantID {
						writeJSON(w, http.StatusForbidden, map[string]string{
							"error":             "invalid_request",
							"error_description": "auth ticket tenant mismatch",
						})
						return
					}
					userIDStr = verifiedUserID.String()
				}
			}
		}
		userID, err := uuid.Parse(userIDStr)
		if err != nil {
			// Load client to determine configured auth methods for dynamic login page.
			loginCtx := tenant.WithContext(r.Context(), &tenant.Context{
				TenantID:       tenantID,
				IsolationLevel: tenant.IsolationShared,
			})
			loginClient, _ := oauthSvc.GetClient(loginCtx, clientID)
			authMethods := []string{"password"}
			if loginClient != nil {
				authMethods = loginClient.GetAuthMethods()
			}
			renderDynamicLoginPage(w, r, tenantID, authMethods, os.Getenv("GGID_URL"), selfRegistrationEnabled(r.Context(), pool, tenantID))
			return
		}

		ctx := tenant.WithContext(r.Context(), &tenant.Context{
			TenantID:       tenantID,
			IsolationLevel: tenant.IsolationShared,
		})

		// (R152, sa-323/325 P2) earlyClient fetched the identical row at the
		// top of this handler (same client_id + tenant); re-querying it here
		// cost a second BEGIN/RLS/SELECT/COMMIT transaction per authorize.
		client := earlyClient
		if err := enforceFAPIAuthorize(client, r); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
			return
		}

		scopes := []string{}
		if scopeParam != "" {
			scopes = strings.Split(scopeParam, " ")
		}
		// (#336-adjacent W1 R147 ledger) input caps on the scope query
		// parameter: a ~1MB scope param (within MaxHeaderBytes) splits into
		// ~500k tokens that then flow through intersectScopes,
		// filterSafeScopes, the consent HMAC, QueryEscape and the JSON echo
		// - several full O(n) passes plus multi-MB allocations per request,
		// replayable post-auth. Real scope strings are tiny; 2048 chars /
		// 64 tokens / 128 chars per token is far above any legitimate use.
		if len(scopeParam) > 2048 || len(scopes) > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope", "error_description": "scope parameter too large"})
			return
		}
		for _, sc := range scopes {
			if len(sc) > 128 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope", "error_description": "scope token too long"})
				return
			}
		}

		// Consent screen: if client requests non-basic scopes and user hasn't
		// explicitly consented, return consent_required response.
		basicScopes := map[string]bool{"openid": true, "profile": true, "email": true}
		hasExtendedScope := false
		for _, s := range scopes {
			if !basicScopes[s] {
				hasExtendedScope = true
				break
			}
		}
		consentGiven := false
		if consentParam := r.URL.Query().Get("consent"); consentParam != "" {
			// Validate signed consent token (HMAC) rather than trusting a bare "true" flag.
			consentGiven = validateConsentToken(consentParam, clientID, userID.String(), scopeParam)
		}
		// grantableScopes is what this request can actually end up granting
		// (client-registered ∩ requested, privileged scopes stripped) - the
		// same reduction CreateAuthorizationCode applies. It is the only thing
		// ever remembered, and the yardstick for whether a remembered grant
		// covers the request.
		grantableScopes := service.GrantedConsentScopes(scopes, client.Scopes)
		// Remembered consent: before asking, consult the persisted grant for
		// the AUTHENTICATED (tenant, user, client) - all three resolved above
		// from the gateway-verified ticket/header and the client registry, never
		// from request parameters. prompt=consent always re-asks. A lookup
		// error fails safe (ask) but is logged, never silently "found".
		consentRemembered := false
		if hasExtendedScope && !consentGiven && promptParam != "consent" {
			covered, cerr := consentGrantCovers(ctx, tenantID, userID, clientID, grantableScopes)
			if cerr != nil {
				slog.Warn("remembered consent lookup failed; requiring consent", "error", cerr,
					"tenant_id", tenantID, "user_id", userID, "client_id", clientID)
			}
			consentRemembered = covered
		}
		if hasExtendedScope && !consentGiven && !consentRemembered {
			// Issue a signed one-time consent token for the UI to pass back.
			consentToken := issueConsentToken(clientID, userID.String(), scopeParam)
			consentURL := "/oauth/authorize?consent=" + url.QueryEscape(consentToken) + "&client_id=" + url.QueryEscape(clientID) + "&redirect_uri=" + url.QueryEscape(redirectURI) + "&response_type=code&scope=" + url.QueryEscape(scopeParam) + "&state=" + url.QueryEscape(state)
			// Carry PKCE forward -- the consent callback goes through the same
			// authorize handler which mandates code_challenge.
			if cc := r.URL.Query().Get("code_challenge"); cc != "" {
				consentURL += "&code_challenge=" + url.QueryEscape(cc)
				if cm := r.URL.Query().Get("code_challenge_method"); cm != "" {
					consentURL += "&code_challenge_method=" + url.QueryEscape(cm)
				}
			}
			// Re-arm identity on the consent callback: the login auth_ticket is
			// single-use and already consumed above, so the consent request would
			// otherwise have no identity and fall back to the login page. Issue a
			// fresh short-lived ticket bound to the same user+tenant. Best-effort:
			// if Redis is unavailable the consent URL still works for
			// JWT-authenticated (X-User-ID) callers.
			if ticket, terr := oauthSvc.IssueAuthTicket(r.Context(), tenantID, userID, scopes, 5*time.Minute); terr == nil {
				consentURL += "&auth_ticket=" + url.QueryEscape(ticket)
			}
			// Carry the OIDC nonce forward too: the consent callback issues the
			// code whose id_token must echo it, otherwise the relying party
			// rejects the id_token after a consent round-trip.
			if n := r.URL.Query().Get("nonce"); n != "" {
				consentURL += "&nonce=" + url.QueryEscape(n)
			}
			// The response mode belongs to what the client asked for: an app that
			// wants the redirect target in a JSON body must get it from the
			// approval round trip as well.
			if wantsJSONRedirect(r) {
				consentURL += "&response_mode=" + responseModeJSON
			}
			clientName := client.Name
			if clientName == "" {
				clientName = clientID
			}
			writeConsentRequired(w, r, consentRequest{
				ClientName:  clientName,
				ClientID:    clientID,
				Scopes:      scopes,
				ApproveURL:  consentURL,
				RedirectURI: redirectURI,
				State:       state,
			})
			return
		}
		if hasExtendedScope && consentGiven {
			// The user just approved: the signed consent token validated against
			// exactly this client + user + scope string. This is the single
			// convergence point of every approval path (hosted consent page,
			// /oauth/consent POST decision=approve, the consent_required JSON's
			// consent_url) - they all re-enter authorize with the token. Persist
			// the union of granted scopes so the next authorize for the same
			// scopes needs no consent (never scopes the token will not carry).
			rememberConsentGrant(ctx, tenantID, userID, clientID, grantableScopes)
		}

		// RAR: read authorization_details parameter (RFC 9396).
		authDetailsJSON := json.RawMessage(nil)
		if ad := r.URL.Query().Get("authorization_details"); ad != "" {
			// Validate it's valid JSON array and check RAR types.
			var details []AuthorizationDetail
			if err := json.Unmarshal([]byte(ad), &details); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "authorization_details is not valid JSON"})
				return
			}
			// SECURITY: Validate each authorization_details element's type and
			// structure via the RAR registry (RFC 9396 §2.1 requires type validation).
			if len(details) > 0 {
				registry := NewRARRegistry()
				if err := registry.ValidateDetails(details, clientID); err != nil {
					// (#522 T7 R306) fixed message - RAR validation internals were
					// echoed verbatim; detail goes to the server log.
					slog.Warn("authorization_details validation failed", "error", err, "client_id", clientID)
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "authorization_details failed validation"})
					return
				}
			}
			authDetailsJSON = json.RawMessage(ad)
		}
		// Also accept from form POST body.
		if len(authDetailsJSON) == 0 && r.Method == http.MethodPost {
			if ad := r.FormValue("authorization_details"); ad != "" {
				var details []AuthorizationDetail
				if err := json.Unmarshal([]byte(ad), &details); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "authorization_details is not valid JSON"})
					return
				}
				if len(details) > 0 {
					registry := NewRARRegistry()
					if err := registry.ValidateDetails(details, clientID); err != nil {
						// (#522 T7 R306) fixed message on the form-body branch too.
						slog.Warn("authorization_details validation failed", "error", err, "client_id", clientID)
						writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "authorization_details failed validation"})
						return
					}
				}
				authDetailsJSON = json.RawMessage(ad)
			}
		}

		code, err := oauthSvc.CreateAuthorizationCode(ctx, &service.AuthorizeRequest{
			TenantID:             tenantID,
			ClientID:             clientID,
			RedirectURI:          redirectURI,
			ResponseType:         responseType,
			Scope:                scopes,
			State:                state,
			Nonce:                nonce,
			CodeChallenge:        codeChallenge,
			CodeChallengeMethod:  codeChallengeMethod,
			UserID:               userID,
			AuthorizationDetails: authDetailsJSON,
			RequestedACR:         acrValues,
		})
		if err != nil {
			slog.Warn("authorize request validation failed", "error", err)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
			return
		}

		// Build redirect URL with code and state.
		redirectURL := redirectURI
		sep := "?"
		if strings.Contains(redirectURL, "?") {
			sep = "&"
		}
		redirectURL += sep + "code=" + url.QueryEscape(code)
		if state != "" {
			redirectURL += "&state=" + url.QueryEscape(state)
		}

		// SECURITY: Prevent code leakage via browser cache and Referer header.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// HTTP 302 redirect to the client's redirect_uri with code and state -
		// or, on request (response_mode=json), that target in a JSON body.
		writeAuthorizeSuccess(w, r, redirectURL, state)
	})

	// Token endpoint (POST)
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()

		// SECURITY (RFC 6749 §2.3.1): token endpoint MUST accept form-urlencoded only.
		// Reject other Content-Types to prevent confusion attacks.
		if ct := r.Header.Get("Content-Type"); ct != "" {
			mediatype, _, err := mime.ParseMediaType(ct)
			if err != nil || mediatype != "application/x-www-form-urlencoded" {
				writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{
					"error":             "invalid_request",
					"error_description": "Content-Type must be application/x-www-form-urlencoded",
				})
				return
			}
		}

		// Pre-parse client_id/client_secret from Basic auth so tenant
		// resolution can use client_id for M2M (client_secret_basic) clients
		// whose client_id is in the Authorization header, not the form body.
		clientID := r.FormValue("client_id")
		clientSecret := r.FormValue("client_secret")
		if clientID == "" || clientSecret == "" {
			if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Basic ") {
				if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authHeader, "Basic ")); err == nil {
					parts := strings.SplitN(string(decoded), ":", 2)
					if len(parts) == 2 {
						if clientID == "" {
							clientID = parts[0]
						}
						if clientSecret == "" {
							clientSecret = parts[1]
						}
					}
				}
			}
		}

		// Resolve tenant ID from X-Tenant-ID header, or tenant_id query param.
		// Fallback to default tenant for DCR flows (MCP clients don't send headers).
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		if tenantIDStr == "" {
			tenantIDStr = r.URL.Query().Get("tenant_id")
		}
		if tenantIDStr == "" {
			// Try to resolve from client_id (for MCP RFC 9728 DCR clients
			// and M2M Basic-auth clients whose client_id is in Authorization header)
			if cid := clientID; cid != "" {
				if resolvedTID, err := oauthSvc.ResolveClientTenant(r.Context(), cid); err == nil {
					tenantIDStr = resolvedTID.String()
				}
			}
		}
		if tenantIDStr == "" {
			// SECURITY (R26 P0): removed DEFAULT_TENANT_ID env fallback --
			// it let attackers bypass tenant isolation by omitting
			// X-Tenant-ID, landing in the default tenant. Let the
			// code-based resolution below handle it, or reject.
		}
		tenantID, _ := uuid.Parse(tenantIDStr)

		grantType := r.FormValue("grant_type")
		code := r.FormValue("code")

		// For authorization_code grant: if no X-Tenant-ID, look up the code's tenant
		if grantType == "authorization_code" && code != "" && tenantID == uuid.Nil {
			if resolvedTID, err := oauthSvc.ResolveTenantFromCode(r.Context(), code); err == nil {
				tenantID = resolvedTID
			}
		}

		if tenantID == uuid.Nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "missing or invalid tenant context"})
			return
		}

		ctx := tenant.WithContext(r.Context(), &tenant.Context{
			TenantID:       tenantID,
			IsolationLevel: tenant.IsolationShared,
		})

		scopeParam := r.FormValue("scope")
		scopes := []string{}
		if scopeParam != "" {
			scopes = strings.Split(scopeParam, " ")
		}

		client, err := oauthSvc.GetClient(ctx, clientID)
		if err != nil {
			// (#412 R213) RFC 6749 §5.2: when the client attempted the
			// Authorization header, unknown client MUST be 401 +
			// WWW-Authenticate - the post-dispatch classifier already does
			// this; the early lookup arm must not diverge (same failure
			// class, two statuses blinded 401-based probing alerts).
			if strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
				w.Header().Set("WWW-Authenticate", "Basic")
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "client not found"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client", "error_description": "client not found"})
			return
		}
		if err := enforceFAPIToken(client, r); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
			return
		}

		var resp *service.TokenResponse
		var tokenErr error

		switch grantType {
		case "authorization_code":
			// SECURITY (RFC 6749 §10.12): CSRF protection via `state` is the CLIENT's
			// responsibility -- the server echoes state back in the authorize redirect
			// and the client compares it before exchanging the code. RFC 6749 §4.1.3
			// defines NO `state` parameter on the token endpoint, so standard clients
			// (the console's /auth/callback page, OIDC libraries, MCP clients) never
			// send it here and MUST NOT be rejected for omitting it. A missing state
			// here is therefore the normal case. If a client does echo state, it must
			// match the one-time value stored at /authorize (replay hardening).
			if stateParam := r.FormValue("state"); stateParam != "" && !oauthSvc.ValidateState(clientID, stateParam) {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error":             "invalid_state",
					"error_description": "state parameter validation failed",
				})
				return
			}
			resp, tokenErr = oauthSvc.ExchangeAuthorizationCode(ctx, &service.TokenExchangeRequest{
				TenantID:     tenantID,
				GrantType:    grantType,
				Code:         r.FormValue("code"),
				RedirectURI:  r.FormValue("redirect_uri"),
				ClientID:     clientID,
				ClientSecret: clientSecret,
				CodeVerifier: r.FormValue("code_verifier"),
				Audience:     r.FormValue("audience"),
			})
		case "refresh_token":
			resp, tokenErr = oauthSvc.RefreshToken(ctx, &service.RefreshTokenRequest{
				TenantID:     tenantID,
				RefreshToken: r.FormValue("refresh_token"),
				ClientID:     clientID,
				ClientSecret: clientSecret,
				Scope:        scopes,
				Audience:     r.FormValue("audience"),
			})
		case service.AuthTicketGrantType:
			// (R279) a one-time auth_ticket for a public client - the grant a
			// device session uses (POST /api/v1/auth/anonymous redeems it
			// server to server). No client secret: the ticket is the proof.
			if r.FormValue("ticket") == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "missing ticket"})
				return
			}
			resp, tokenErr = oauthSvc.AuthTicketGrant(ctx, &service.AuthTicketGrantRequest{
				TenantID:   tenantID,
				ClientID:   clientID,
				AuthTicket: r.FormValue("ticket"),
			})
		case "client_credentials":
			resp, tokenErr = oauthSvc.ClientCredentials(ctx, &service.ClientCredentialsRequest{
				TenantID:     tenantID,
				ClientID:     clientID,
				ClientSecret: clientSecret,
				Scope:        scopes,
				Audience:     r.FormValue("audience"),
			})
		case "password":
			// RFC 6749 §4.3: Resource Owner Password Credentials Grant.
			// The OAuth service verifies credentials via the auth service,
			// then issues its own token (unified issuer model).
			// Inject client IP and User-Agent for session audit tracking.
			ctx = service.WithClientInfo(ctx, clientIP(r), r.UserAgent())
			resp, tokenErr = oauthSvc.PasswordGrant(ctx, &service.PasswordGrantRequest{
				TenantID:     tenantID,
				Username:     r.FormValue("username"),
				Password:     r.FormValue("password"),
				ClientID:     clientID,
				ClientSecret: clientSecret, // (#412 R213) merged Basic+body
				Scope:        scopes,
				Audience:     r.FormValue("audience"),
				MFACode:      r.FormValue("mfa_code"),
				BackupCode:   r.FormValue("backup_code"),
			})
		case "urn:ietf:params:oauth:grant-type:device_code":
			// SECURITY: RFC 8628 §3.4.1 requires confidential clients to authenticate.
			if client.IsConfidential() && client.TokenEndpointAuthMethod != "none" {
				ok, _ := crypto.VerifyPassword(clientSecret, client.ClientSecretHash)
				if !ok {
					writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "client authentication failed"})
					return
				}
			}
			resp, tokenErr = oauthSvc.PollDeviceToken(ctx, r.FormValue("device_code"), clientID)
			if tokenErr != nil {
				// RFC 8628 uses specific error codes for polling.
				errMsg := tokenErr.Error()
				switch errMsg {
				case "authorization_pending":
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "authorization_pending"})
				case "slow_down":
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "slow_down"})
				case "expired_token":
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expired_token"})
				case "access_denied":
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_denied"})
				default:
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "authentication failed"})
				}
				return
			}
		case "urn:ietf:params:oauth:grant-type:jwt-bearer":
			// RFC 7523: JWT bearer assertion grant.
			assertion := r.FormValue("assertion")
			if assertion == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "assertion parameter is required for jwt-bearer grant"})
				return
			}
			resp, tokenErr = oauthSvc.JWTBearerGrant(ctx, &service.JWTBearerRequest{
				TenantID:     tenantID,
				ClientID:     clientID,
				ClientSecret: clientSecret, // (#411 R212) sibling parity
				Assertion:    assertion,
				Scope:        scopes,
				Issuer:       cfg.Issuer,
			})
		case "urn:ietf:params:oauth:grant-type:ciba": // CIBA (RFC 9126) token polling
			authReqID := r.FormValue("auth_req_id")
			if authReqID == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "auth_req_id is required for CIBA grant"})
				return
			}
			resp, tokenErr = oauthSvc.PollCIBAToken(ctx, tenantID, authReqID, clientID, clientSecret) // (#412 R213) merged Basic+body
		default:
			// RFC 8693 Token Exchange.
			if grantType == "urn:ietf:params:oauth:grant-type:token-exchange" {
				resp, tokenErr = oauthSvc.ExchangeTokenRFC8693(ctx, &service.RFC8693ExchangeRequest{
					TenantID:         tenantID,
					ClientID:         clientID,
					ClientSecret:     clientSecret,
					SubjectToken:     r.FormValue("subject_token"),
					SubjectTokenType: r.FormValue("subject_token_type"),
					ActorToken:       r.FormValue("actor_token"),
					ActorTokenType:   r.FormValue("actor_token_type"),
					Scope:            scopes,
					Resource:         r.FormValue("resource"),
				})
				if tokenErr == nil {
					// RFC 8693 requires issued_token_type in response.
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("Pragma", "no-cache")
					writeJSON(w, http.StatusOK, map[string]any{
						"access_token":      resp.AccessToken,
						"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
						"token_type":        "Bearer",
						"expires_in":        resp.ExpiresIn,
						"scope":             resp.Scope,
					})
					return
				}
			} else {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
				return
			}
		}

		if tokenErr != nil {
			// (R485 sa-56 F1) classification BEFORE the audit publish and via
			// typed errors, not message substrings. The old substring chain
			// (a) missed "context deadline exceeded" / pool exhaustion and
			// returned 400 invalid_grant for DB outages, (b) audited the
			// failure as user.login BEFORE classifying - an infra storm fed
			// brute-force/MFA-fatigue detection with false login failures
			// and leaked internal error text into tenant-visible metadata,
			// (c) returned 500 with zero log lines.
			kind, status, body := classifyTokenError(tokenErr)
			if status == http.StatusInternalServerError {
				slog.Error("oauth token issuance failed", "grant_type", r.FormValue("grant_type"), "error", tokenErr)
			}
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Basic")
			}
			// Audit only business failures (bad credentials / MFA step) as
			// user.login; client-auth and infra failures are not user
			// events.
			if kind == tokenErrBusiness && r.FormValue("grant_type") == "password" && auditPub != nil {
				ev := audit.NewEvent("user.login", "failure", tenantID, uuid.Nil)
				ev.ResourceType = "auth"
				ev.IPAddress = clientIP(r)
				ev.Metadata = map[string]any{"username": r.FormValue("username"), "error": tokenErr.Error()}
				auditPub.PublishAsync(ev)
			}
			writeJSON(w, status, body)
			return
		}

		// DPoP proof verification (RFC 9449): if the client sends a DPoP header,
		// validate the proof and bind the issued access token to the DPoP key.
		dpopHeader := r.Header.Get("DPoP")
		if dpopHeader != "" {
			proof, err := service.ParseDPoPHeader(dpopHeader, "POST", r.URL.String())
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error":             "invalid_dpop_proof",
					"error_description": "DPoP proof validation failed",
				})
				return
			}
			// Validate htm/htu match the token endpoint and check freshness (prevent replay).
			// (#186 R73) two-sided window: future-dated iat used to pass here
			// (negative Sub) - ParseDPoPHeader now rejects it too; keep the
			// consumption-point belt in sync with the same skew bound.
			if d := time.Now().UTC().Sub(proof.IssuedAt); proof.JTI == "" || d > 5*time.Minute || d < -30*time.Second {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error":             "invalid_dpop_proof",
					"error_description": "DPoP proof expired or missing nonce",
				})
				return
			}
			// RFC 9449 §11.1: jti is single-use within the freshness window.
			// The dedicated DPoPVerifier with usedNonces was never wired in --
			// this enforces it at the actual consumption point.
			if !consumeDPoPJTI(proof.JTI) {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error":             "invalid_dpop_proof",
					"error_description": "DPoP proof replay detected",
				})
				return
			}
			// Bind the access token to the DPoP key thumbprint.
			jkt := computeKeyThumbprint(proof.PublicKey)
			if resp != nil && resp.AccessToken != "" && TryBindTokenToDPoP(r.Context(), resp.AccessToken, jkt) { // (#175 R70) write-once: never silently rebind
				resp.TokenType = "DPoP"
			}
		}

		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")

		// Publish audit event for token issuance.
		if resp != nil && auditPub != nil {
			actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
			event := audit.NewEvent("token_issued", "success", tenantID, actorID)
			event.ResourceType = "oauth_token"
			event.IPAddress = clientIP(r)
			event.UserAgent = r.UserAgent()
			event.Metadata = map[string]any{"client_id": r.FormValue("client_id"), "grant_type": r.FormValue("grant_type")}
			auditPub.PublishAsync(event)
		}

		writeJSON(w, http.StatusOK, resp)
	})

	// UserInfo endpoint (GET)
	mux.HandleFunc("/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}

		// Extract Bearer token from Authorization header.
		authHeader := r.Header.Get("Authorization")
		token := extractBearerToken(authHeader)
		if token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "error_description": "bearer token required"})
			return
		}

		userInfo, err := oauthSvc.GetUserInfo(token)
		if err != nil {
			w.Header().Set("WWW-Authenticate", "Bearer error=\"invalid_token\"")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "error_description": "request validation failed"})
			return
		}

		writeJSON(w, http.StatusOK, userInfo)
	})

	// Back-channel logout (OIDC Session Management 1.0)
	mux.HandleFunc("/oauth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()

		logoutToken := r.FormValue("logout_token")
		if logoutToken == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "logout_token is required"}})
			return
		}

		// Parse as a back-channel logout token (OIDC Back-Channel Logout spec).
		claims, err := oauthSvc.ParseBackchannelLogoutToken(logoutToken)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid logout token"}})
			return
		}

		// Revoke the token.
		if err := oauthSvc.RevokeToken(logoutToken); err != nil {
			slog.Error("backchannel logout: failed to revoke logout token", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "revocation_failed", "message": "logout token revocation failed"}})
			return
		}

		// Extract session ID for back-channel notification.
		sub := ""
		sid := ""
		if v, ok := claims["sub"]; ok {
			if s, ok := v.(string); ok {
				sub = s
			}
		}
		if v, ok := claims["sid"]; ok {
			if s, ok := v.(string); ok {
				sid = s
			}
		}

		// (#189 R74) register the terminated session so IntrospectToken
		// (and any later sub/sid check) reports the tokens inactive.
		oauthSvc.BackchannelLogout(sub, sid)

		writeJSON(w, http.StatusOK, map[string]any{
			"status": "logged_out",
			"sub":    sub,
			"sid":    sid,
		})
	})

	// Token revocation (RFC 7009 §2.1 requires client authentication)
	mux.HandleFunc("/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()
		token := r.FormValue("token")
		tokenTypeHint := r.FormValue("token_type_hint")

		// RFC 7009 §2.1: require client authentication.
		// But allow public clients (e.g., SPAs) to revoke their own tokens
		// by providing the token itself as proof of possession.
		if !introspectRequestAuthenticated(oauthSvc, r) {
			// Fallback for public clients: if a valid token is provided in the
			// form body, verify it's active and use it as implicit auth.
			// This lets password-grant clients revoke without client_secret.
			if token == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
				return
			}
			// Proof of possession must accept BOTH token kinds the endpoint is
			// documented to revoke (token_type_hint=access_token|refresh_token).
			// IntrospectToken is JWT-only, so an opaque refresh token always
			// failed this gate -> 401 -> the refresh token survived logout
			// (pentest 2026-12-01, S2 follow-up). IsRefreshTokenLive is a
			// non-consuming read of the same Redis index the refresh flow uses.
			// Unknown / already-revoked / expired values of either kind still
			// fall through to 401, so nothing here becomes an oracle.
			resp := oauthSvc.IntrospectToken(token)
			if (resp == nil || !resp.Active) && !oauthSvc.IsRefreshTokenLive(token) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
				return
			}
			// Token is active -- proceed with revocation.
		}

		// RFC 7009 §2.1: verify the authenticated client owns the token.
		authClientID := extractAuthClientID(r)
		if authClientID != "" && token != "" {
			if !oauthSvc.ValidateTokenOwnership(token, authClientID) {
				// Client doesn't own this token -- still return 200 per RFC.
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		// (#770 R500) discarding the error and writing 200 unconditionally made a
		// failed revocation of an ACTIVE token look successful (the
		// public-client path just verified this token is live). Mirror the
		// backchannel logout sibling: infra failure -> 503.
		if err := oauthSvc.RevokeToken(token, tokenTypeHint); err != nil {
			slog.Error("oauth: token revocation failed", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "revocation_failed", "message": "token revocation failed"}})
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	// Token revocation route alias (RFC 7009)
	mux.HandleFunc("/api/v1/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()
		token := r.FormValue("token")
		tokenTypeHint := r.FormValue("token_type_hint")
		if !introspectRequestAuthenticated(oauthSvc, r) {
			// Public client fallback: verify token is active. Accept a live
			// opaque refresh token as proof of possession too (see /oauth/revoke).
			if token == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
				return
			}
			resp := oauthSvc.IntrospectToken(token)
			if (resp == nil || !resp.Active) && !oauthSvc.IsRefreshTokenLive(token) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
				return
			}
		}
		// SECURITY (RFC 7009 §2.1): verify token ownership before revoking.
		authClientID := extractAuthClientID(r)
		if authClientID != "" && token != "" {
			if !oauthSvc.ValidateTokenOwnership(token, authClientID) {
				w.WriteHeader(http.StatusOK) // silent per RFC
				return
			}
		}
		// (#770 R500) discarding the error and writing 200 unconditionally made a
		// failed revocation of an ACTIVE token look successful (the
		// public-client path just verified this token is live). Mirror the
		// backchannel logout sibling: infra failure -> 503.
		if err := oauthSvc.RevokeToken(token, tokenTypeHint); err != nil {
			slog.Error("oauth: token revocation failed", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "revocation_failed", "message": "token revocation failed"}})
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	// Back-channel logout (OIDC Back-Channel Logout)
	mux.HandleFunc("/api/v1/oauth/backchannel-logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()

		logoutToken := r.FormValue("logout_token")
		if logoutToken == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "logout_token is required"})
			return
		}

		// Parse the logout token (JWT) to extract sub/sid for session cleanup.
		claims, err := oauthSvc.ParseBackchannelLogoutToken(logoutToken)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_logout_token", "error_description": "request validation failed"})
			return
		}

		// Revoke all tokens for this subject/session.
		sub, _ := claims["sub"].(string)
		sid, _ := claims["sid"].(string)
		if sub != "" || sid != "" {
			oauthSvc.BackchannelLogout(sub, sid)
		}

		writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
	})

	// Dynamic client registration route alias (RFC 7591)
	mux.HandleFunc("/api/v1/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		var req service.DynamicRegistrationRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid request body"}})
			return
		}
		// Inject tenant context from header or query param.
		ctx, err := injectTenantContext(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
			return
		}
		// (#310 R127) the six-knob DCR security config previously had zero
		// consumers - 'open registration disabled' did nothing on this
		// unauthenticated endpoint. Enforce it here (all knobs live in this
		// package; the service layer stays knob-free).
		cfg := getDynamicRegistrationConfig()
		if !cfg.AllowOpenRegistration {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "operation_not_allowed", "error_description": "dynamic client registration is disabled on this server"})
			return
		}
		// (#1008 R81) tenant allowlist: the caller is unauthenticated and the
		// tenant came from ?tenant_id= (client-chosen). Without this gate an
		// open-registration deployment minted Enabled:true confidential
		// clients into ANY existing tenant.
		if !dcrTenantAllowed(cfg, tcTenantID(ctx)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid_tenant", "error_description": "tenant is not permitted for dynamic client registration"})
			return
		}
		if cfg.MaxRedirectURIs > 0 && len(req.RedirectURIs) > cfg.MaxRedirectURIs {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": "too many redirect_uris"})
			return
		}
		if cfg.RequireSoftwareStatement && req.SoftwareID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": "software_statement (software_id) is required"})
			return
		}
		// Metadata URI family gets the same scheme check redirect_uris have
		// (javascript:/data: logo_uri = consent-page phishing vector).
		validateDCRURI := func(field, uri string) bool {
			if uri == "" {
				return true
			}
			parsed, perr := url.Parse(uri)
			return perr == nil && (parsed.Scheme == "http" || parsed.Scheme == "https")
		}
		for _, m := range []struct {
			field, uri string
			enabled    bool
		}{
			{"client_uri", req.ClientURI, cfg.ClientURIValidation},
			{"logo_uri", req.LogoURI, cfg.LogoURIValidation},
			// policy/tos/jwks always validated - they render or fetch like the above.
			{"policy_uri", req.PolicyURI, true},
			{"tos_uri", req.TosURI, true},
			{"jwks_uri", req.JwksURI, true},
		} {
			if m.enabled && !validateDCRURI(m.field, m.uri) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": m.field + " must use http or https scheme"})
				return
			}
		}
		result, err := oauthSvc.DynamicClientRegister(ctx, &req)
		if err != nil {
			// (#311 R128) same classification as the extracted handler - the
			// alias previously swallowed everything as a silent 400 AND missed
			// the public-client secret scrub below (lockstep drift).
			if ggErr, ok := pkgerros.AsGGIDError(err); ok && ggErr.Code == pkgerros.ErrInvalidArgument {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": ggErr.Message})
				return
			}
			slog.Error("DCR: dynamic client registration failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "registration temporarily unavailable"})
			return
		}
		// RFC 7591: public clients must not receive a client_secret (sa-234:
		// the alias was missing this scrub the extracted handler has).
		if req.TokenEndpointAuthMethod == "none" {
			result.ClientSecret = ""
		}
		writeJSON(w, http.StatusCreated, result)
	})

	// Token introspection -- requires client authentication per RFC 7662 §2.1
	mux.HandleFunc("/oauth/introspect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()

		// RFC 7662 §2.1: introspection endpoint MUST require client authentication.
		// Client credentials are verified against the registry; a Bearer token
		// must itself be an active token (resource-server pattern).
		if !introspectRequestAuthenticated(oauthSvc, r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}

		token := r.FormValue("token")
		if token == "" {
			writeJSON(w, http.StatusOK, map[string]bool{"active": false})
			return
		}

		result := oauthSvc.IntrospectTokenCached(token)
		// (#71 R33) cross-tenant introspection is masked, not disclosed.
		if maskIntrospectIfCrossTenant(oauthSvc, r, result) {
			writeJSON(w, http.StatusOK, map[string]bool{"active": false})
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("/api/v1/oauth/introspect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()

		// RFC 7662 §2.1: introspection endpoint MUST require client authentication.
		// Client credentials are verified against the registry; a Bearer token
		// must itself be an active token (resource-server pattern).
		if !introspectRequestAuthenticated(oauthSvc, r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}

		token := r.FormValue("token")
		if token == "" {
			writeJSON(w, http.StatusOK, map[string]bool{"active": false})
			return
		}
		result := oauthSvc.IntrospectTokenCached(token)
		// (#71 R33) cross-tenant introspection is masked, not disclosed.
		if maskIntrospectIfCrossTenant(oauthSvc, r, result) {
			writeJSON(w, http.StatusOK, map[string]bool{"active": false})
			return
		}
		writeJSON(w, http.StatusOK, result)
	})

	// (#310 R127) extracted from an inline closure for testability; the six
	// DCR security knobs are enforced inside (the Server literal does not
	// exist yet at registration time, so this is a package function).
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		handleDCRRegister(oauthSvc, w, r)
	})

	// OAuth Consent Screen
	mux.HandleFunc("/oauth/consent", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}

		clientID := r.URL.Query().Get("client_id")
		scopeParam := r.URL.Query().Get("scope")
		redirectURI := r.URL.Query().Get("redirect_uri")
		state := r.URL.Query().Get("state")

		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			decision := r.FormValue("decision")
			if decision == "approve" {
				// P1-1: Issue a signed consent token instead of bare consent=true.
				// Extract userID from JWT context (set by gateway).
				userID := extractUserIDForConsent(r)
				consentToken := issueConsentToken(clientID, userID, scopeParam)
				if consentToken == "" {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "consent signing unavailable"})
					return
				}
				authURL := "/oauth/authorize?consent=" + url.QueryEscape(consentToken) + "&client_id=" + url.QueryEscape(clientID) + "&redirect_uri=" + url.QueryEscape(redirectURI) + "&response_type=code&scope=" + url.QueryEscape(scopeParam) + "&state=" + url.QueryEscape(state)
				writeJSON(w, http.StatusOK, map[string]string{
					"status":       "approved",
					"redirect_url": authURL,
				})
			} else {
				writeJSON(w, http.StatusOK, map[string]string{
					"status":       "denied",
					"redirect_url": sanitizeRedirectURL(redirectURI) + "?error=access_denied&state=" + url.QueryEscape(state),
				})
			}
			return
		}

		var scopes []string
		if scopeParam != "" {
			scopes = strings.Split(scopeParam, " ")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "consent_required",
			"client_id":    clientID,
			"scopes":       scopes,
			"redirect_uri": redirectURI,
			"state":        state,
			"message":      "Review and approve the requested permissions",
		})
	})

	// --- SAML 2.0 IdP skeleton ---

	mux.HandleFunc("/saml/metadata", func(w http.ResponseWriter, r *http.Request) {
		entityID := cfg.Issuer + "/saml"
		meta := samlMetadata(entityID, cfg.Issuer)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(meta))
	})

	mux.HandleFunc("/saml/acs", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()
		samlResponseB64 := r.FormValue("SAMLResponse")
		if samlResponseB64 == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "missing SAMLResponse"}})
			return
		}

		rawXML, err := base64.StdEncoding.DecodeString(samlResponseB64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid base64 encoding"}})
			return
		}

		// Federation TrustChainValidator: reject untrusted IdPs before parsing assertion.
		if trustValidator != nil {
			samlIssuer := extractSAMLIssuer(rawXML)
			if samlIssuer != "" {
				tenantIDStr := r.Header.Get("X-Tenant-ID")
				if err := trustValidator.ValidateSAMLIssuer(r.Context(), tenantIDStr, samlIssuer); err != nil {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "untrusted_saml_issuer", "detail": "validation failed"})
					return
				}
			}
		}

		// Security: real XML-DSig verification with the configured IdP
		// certificate (sys_config saml_config.idp_cert). Fails closed: if no
		// trusted IdP certificate is configured, all assertions are rejected.
		trustCfg, certErr := samlACSTrustConfig(r, pool)
		if certErr != nil {
			slog.Warn("SAML ACS: no trusted IdP certificate", "error", certErr)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "permission_denied", "message": "saml_idp_not_configured", "detail": "no trusted IdP certificate configured"}})
			return
		}
		assertion, err := saml.VerifySignedAssertion(rawXML, trustCfg.Cert)
		if err != nil {
			slog.Warn("SAML ACS: assertion verification failed", "error", err)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "permission_denied", "message": "invalid_signature", "detail": "SAML assertion signature verification failed"}})
			return
		}

		// Security: replay protection. This ACS never issues server-side
		// AuthnRequests, so a solicited response (non-empty InResponseTo)
		// cannot be correlated with a request we made -- reject it. Only
		// IdP-initiated (unsolicited) assertions are accepted.
		if irt := assertion.InResponseTo(); irt != "" {
			slog.Warn("SAML ACS: unsolicited-only endpoint received InResponseTo", "in_response_to", irt)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "permission_denied", "message": "unexpected_in_response_to", "detail": "SP-initiated responses are not accepted by this ACS (no request store)"}})
			return
		}

		// Security: Issuer must match the configured IdP entityID (when set).
		if trustCfg.IdPEntityID != "" && assertion.Issuer != trustCfg.IdPEntityID {
			slog.Warn("SAML ACS: issuer mismatch", "got", assertion.Issuer, "want", trustCfg.IdPEntityID)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "permission_denied", "message": "issuer_mismatch", "detail": "assertion issuer does not match configured IdP entityID"}})
			return
		}

		// Security: audience restriction is mandatory -- the assertion must be
		// addressed to this SP. Empty audience is rejected.
		spEntityID := trustCfg.SPEntityID
		if spEntityID == "" {
			spEntityID = cfg.Issuer + "/saml/metadata"
		}
		if assertion.Conditions.AudienceRestriction.Audience != spEntityID {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "permission_denied", "message": "audience_mismatch", "detail": "assertion audience does not match SP entity ID"}})
			return
		}

		attrs := saml.ExtractAttributes(assertion)
		nameID := assertion.Subject.NameID

		email := nameID
		if vals, ok := attrs["mail"]; ok && len(vals) > 0 {
			email = vals[0]
		}
		displayName := ""
		if vals, ok := attrs["displayName"]; ok && len(vals) > 0 {
			displayName = vals[0]
		}

		tenantIDStr := r.Header.Get("X-Tenant-ID")
		// (#678 R61) the discarded parse error minted uuid.Nil-tenant bearer
		// tokens when the gateway header was missing/malformed - the token
		// endpoint (:882-897) fail-closes on the same condition; the SAML
		// ACS path must match (sa-15 F1).
		tenantID, err := samlACSTenant(tenantIDStr)
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "missing or invalid tenant context")
			return
		}

		accessToken, expiresIn, err := oauthSvc.IssueSAMLToken(tenantID, nameID, email, displayName)
		if err != nil {
			writeInternalError(w, "IssueSAMLToken", err)
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": accessToken,
			"token_type":   "Bearer",
			"expires_in":   expiresIn,
			"saml_subject": nameID,
			"email":        email,
			"name":         displayName,
		})
	})

	mux.HandleFunc("/saml/sso", func(w http.ResponseWriter, r *http.Request) {
		// SP-initiated SSO: generate a SAML AuthnRequest and redirect to IdP.
		entityID := cfg.Issuer + "/saml/metadata"
		acsURL := cfg.Issuer + "/saml/acs"
		idpSSOURL := r.URL.Query().Get("idp")
		if idpSSOURL == "" {
			idpSSOURL = cfg.Issuer + "/saml/idp/sso"
		} else {
			// SECURITY: Validate idp URL to prevent open redirect / SSRF.
			// Only allow https:// or relative / URLs.
			parsedIDP, err := url.Parse(idpSSOURL)
			if err != nil || (parsedIDP.Scheme != "https" && parsedIDP.Scheme != "") || (parsedIDP.Scheme == "" && !strings.HasPrefix(idpSSOURL, "/")) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid idp URL"})
				return
			}
		}

		sp := &saml.ServiceProvider{
			EntityID:             entityID,
			ACSURL:               acsURL,
			WantAssertionsSigned: true,
		}

		authnReq := saml.BuildAuthnRequest(sp, idpSSOURL)
		encoded, err := authnReq.EncodeForRedirect()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to encode SAML AuthnRequest"}})
			return
		}

		redirectURL := idpSSOURL + "?SAMLRequest=" + url.QueryEscape(encoded)
		http.Redirect(w, r, redirectURL, http.StatusFound)
	})

	mux.HandleFunc("/saml/slo", func(w http.ResponseWriter, r *http.Request) {
		// (#1000 R77) fabricated-output family round 4: this endpoint used
		// to answer 200 {"status":"success","message":"logout processed"}
		// without verifying the LogoutRequest signature, terminating any
		// session, or returning a LogoutResponse - a federated SP recorded
		// "IdP logout processed" while every session/token stayed alive.
		// SLO needs an IdP session-index registry that does not exist yet,
		// so the endpoint answers honestly instead of fabricating success;
		// the metadata no longer advertises SingleLogoutService, so new SP
		// integrations will not send SLO traffic here at all.
		if err := r.ParseForm(); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid form data")
			return
		}
		samlRequest := r.FormValue("SAMLRequest")
		samlResponse := r.FormValue("SAMLResponse")
		if samlRequest == "" && samlResponse == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "missing SAMLRequest or SAMLResponse"}})
			return
		}
		writeJSONError(w, r, http.StatusNotImplemented, "SAML single logout is not implemented: no IdP session-index registry exists; sessions remain active (see issue #1000)")
	})

	// --- SAML 2.0 IdP endpoints (GGID as Identity Provider) ---

	mux.HandleFunc("/saml/idp/metadata", func(w http.ResponseWriter, r *http.Request) {
		idp := samlIdP()
		meta, err := idp.GenerateIdPMetadata()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to generate IdP metadata"}})
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(meta)
	})

	mux.HandleFunc("/saml/idp/sso", func(w http.ResponseWriter, r *http.Request) {
		// IdP SSO: receive SAMLRequest (AuthnRequest) from an SP, return signed SAML Response
		_ = r.ParseForm()
		samlRequestB64 := r.FormValue("SAMLRequest")
		relayState := r.FormValue("RelayState")
		authHeader := r.Header.Get("Authorization")
		bearerToken := ""
		if strings.HasPrefix(authHeader, "Bearer ") {
			bearerToken = strings.TrimPrefix(authHeader, "Bearer ")
		}
		if bearerToken == "" {
			bearerToken = r.URL.Query().Get("token")
		}

		if samlRequestB64 == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "missing SAMLRequest"}})
			return
		}

		// Decode the AuthnRequest (base64 + deflate)
		rawCompressed, err := base64.StdEncoding.DecodeString(samlRequestB64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid base64"}})
			return
		}
		rawReader := bytes.NewReader(rawCompressed)
		flateReader := flate.NewReader(rawReader)
		// SECURITY (#4): cap decompressed size at 1MB. Flate ratio is ~1032:1,
		// so a 7.5MB body could otherwise inflate to ~7.7GB (unauthenticated
		// memory-exhaustion DoS). Real AuthnRequests are a few KB. limit+1 lets
		// us detect overflow instead of silently truncating.
		const maxAuthnXML = 1 << 20
		rawXML, err := io.ReadAll(io.LimitReader(flateReader, maxAuthnXML+1))
		flateReader.Close()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "failed to decompress SAMLRequest"}})
			return
		}
		if len(rawXML) > maxAuthnXML {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "SAMLRequest too large"}})
			return
		}

		// Parse AuthnRequest to extract SP info
		spEntityID, spACSURL, requestID := parseAuthnRequest(rawXML)

		// SECURITY (#6): RelayState is echoed into Location/HTML - cap at 8KB
		// (SAML deployments use 80B-8KB) to prevent response amplification.
		if len(relayState) > 8<<10 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "RelayState too large"}})
			return
		}

		// If no bearer token, redirect to login with callback
		if bearerToken == "" {
			// SECURITY (#2): QueryEscape SAMLRequest (base64 contains +/= which
			// corrupts to spaces) and RelayState (prevents query-param injection).
			loginURL := cfg.Issuer + "/api/v1/auth/verify?redirect=/saml/idp/sso&SAMLRequest=" + url.QueryEscape(samlRequestB64)
			if relayState != "" {
				loginURL += "&RelayState=" + url.QueryEscape(relayState)
			}
			http.Redirect(w, r, loginURL, http.StatusFound)
			return
		}

		// Verify the bearer token to get user info
		claims, err := oauthSvc.ParseAccessTokenWithAudience(bearerToken, oauthSvc.GetIssuer())
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token", "detail": "validation failed"})
			return
		}

		// Extract user identity from claims
		nameID := ""
		if sub, ok := claims["sub"].(string); ok {
			nameID = sub
		}
		email := nameID
		if e, ok := claims["email"].(string); ok && e != "" {
			email = e
		}
		displayName := ""
		if dn, ok := claims["name"].(string); ok {
			displayName = dn
		}

		// SECURITY (#2): never sign assertions for unregistered SPs. The
		// entityID + ACS URL pair from the (unauthenticated) AuthnRequest must
		// exist in the saml_service_providers allowlist. Fails closed on any
		// lookup error so no assertion is ever minted for an unverified SP.
		registered, lookupErr := validateSPRegistration(r.Context(), pool, spEntityID, spACSURL)
		if lookupErr != nil {
			// (#8) infrastructure failure - 503, not a misleading 400.
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "unavailable", "message": "SP registry unavailable", "detail": "try again later"}})
			return
		}
		if !registered {
			// SECURITY (#5): truncate before logging - full attacker-controlled
			// strings can be megabytes (log-flood amplification).
			slog.Warn("SAML IdP SSO: unregistered SP rejected",
				"entity_id", truncateForLog(spEntityID, 64), "acs_url", truncateForLog(spACSURL, 128))
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "service provider not registered", "detail": "this SP is not in the allowlist; contact the platform administrator"}})
			return
		}

		// Build IdP and create signed SAML Response
		idp := samlIdP()
		respXML, err := idp.BuildSAMLResponse(&saml.SAMLResponseRequest{
			Destination:  spACSURL,
			Audience:     spEntityID,
			NameID:       email,
			NameIDFormat: saml.NameIDFormatEmailAddress,
			Attributes: map[string][]string{
				"email":       {email},
				"displayName": {displayName},
			},
			InResponseTo: requestID,
			RelayState:   relayState,
		})
		if err != nil {
			writeInternalError(w, "BuildSAMLResponse", err)
			return
		}

		// Return SAML Response via HTTP-POST binding
		encoded := saml.EncodeResponseForPOST(respXML)
		// SECURITY: HTML-escape all user-influenced values to prevent reflected XSS.
		// RelayState and ACS URL come from user-controlled SAML requests.
		html := fmt.Sprintf(`<!DOCTYPE html><html><body onload="document.forms[0].submit()"><form method="POST" action="%s"><input type="hidden" name="SAMLResponse" value="%s"/><input type="hidden" name="RelayState" value="%s"/></form></body></html>`,
			html.EscapeString(spACSURL), html.EscapeString(encoded), html.EscapeString(relayState))
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("/saml/idp/slo", func(w http.ResponseWriter, r *http.Request) {
		// (#1000 R77) twin of /saml/slo: this endpoint claimed "IdP logout
		// processed" with no signature verification, no session termination,
		// and no LogoutResponse. Honest 501; GenerateIdPMetadata no longer
		// renders SingleLogoutService when SLOURL is empty, and buildIdP
		// now leaves it empty.
		if err := r.ParseForm(); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid form data")
			return
		}
		samlRequest := r.FormValue("SAMLRequest")
		samlResponse := r.FormValue("SAMLResponse")
		if samlRequest == "" && samlResponse == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "missing SAMLRequest or SAMLResponse"}})
			return
		}
		writeJSONError(w, r, http.StatusNotImplemented, "SAML single logout is not implemented: no IdP session-index registry exists; sessions remain active (see issue #1000)")
	})

	// --- OAuth Client Management REST API ---

	mux.HandleFunc("/api/v1/oauth/clients", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/oauth/clients/scope-matrix" {
			handleScopeMatrix(w, r)
			return
		}
		// Inject tenant context.
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "valid X-Tenant-ID header required"}})
			return
		}

		ctx := tenant.WithContext(r.Context(), &tenant.Context{
			TenantID:       tenantID,
			IsolationLevel: tenant.IsolationShared,
		})

		switch r.Method {
		case http.MethodPost:
			// Register a new OAuth client.
			var body struct {
				Name                    string   `json:"client_name"`
				AltName                 string   `json:"name"` // fallback: many clients send "name" not "client_name"
				Type                    string   `json:"type"`
				GrantTypes              []string `json:"grant_types"`
				ResponseTypes           []string `json:"response_types"`
				RedirectURIs            []string `json:"redirect_uris"`
				Scopes                  []string `json:"scopes"`
				TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
				AuthMethods             []string `json:"auth_methods"`
				Description             string   `json:"description"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid request body"}})
				return
			}
			if body.Name == "" {
				body.Name = body.AltName
			}

			clientType := domain.ClientType(body.Type)
			if clientType == "" {
				clientType = domain.ClientTypeConfidential
			}
			if !clientType.IsValid() {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid client type"}})
				return
			}

			// (#159 R64) the ADMIN path used to skip name-length validation
			// (the DCR path enforced none either until #325 R139): name overflowed oauth_clients.name
			// VARCHAR(100) -> pgx 500, and redirect URIs were stored raw
			// (javascript:/data: schemes flow into the authorize redirect).
			if len(body.Name) > 100 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "client_name too long (max 100)"}})
				return
			}
			// (R150, sa-315/317 P2) description is stored verbatim in the
			// metadata JSONB (no dedicated column) and echoed by
			// ListClients (20/page) - under the 1MB handler body cap a
			// tenant admin could park ~1MB descriptions and bloat every
			// admin list response. 4096 is far above any legitimate use.
			if len(body.Description) > 4096 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "description too long (max 4096)"}})
				return
			}
			if len(body.RedirectURIs) > 100 { // (#168 R67) count cap
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many redirect_uris (max 100)"}})
				return
			}
			for _, uri := range body.RedirectURIs {
				if len(uri) > 2048 { // (#168 R67) element cap
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "redirect_uri too long (max 2048): " + uri}})
					return
				}
				// Web URIs as before; a native app's private-use scheme is admitted
				// for a public client only (see checkClientRedirectURI).
				if err := checkClientRedirectURI(uri, clientType == domain.ClientTypePublic); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": err.Error()}})
					return
				}
			}
			// (#782 F1 R32) The three sibling arrays had none of the caps their
			// redirect_uris sibling got (#168): scopes had a charset/blocklist
			// (FilterSafeScopes) but no count/element cap, and grant/response
			// types passed through raw - 1KB garbage strings persisted and
			// echoed in every ListClients page. Enum mirrors what the token
			// endpoint actually dispatches on (server.go:999-1083 + :1107).
			if len(body.GrantTypes) > 16 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many grant_types (max 16)"}})
				return
			}
			validGrants := map[string]bool{
				"authorization_code": true, "refresh_token": true, "client_credentials": true, "password": true,
				"urn:ietf:params:oauth:grant-type:device_code": true, "urn:ietf:params:oauth:grant-type:jwt-bearer": true, "urn:ietf:params:oauth:grant-type:token-exchange": true,
			}
			for _, g := range body.GrantTypes {
				if len(g) > 128 || !validGrants[g] {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "unsupported or too long (max 128) grant_type: " + g}})
					return
				}
			}
			if len(body.ResponseTypes) > 16 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many response_types (max 16)"}})
				return
			}
			for _, rt := range body.ResponseTypes {
				if len(rt) > 128 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "response_type too long (max 128): " + rt}})
					return
				}
				// space-separated combination per OAuth2/OIDC; each word must
				// be a standard response type.
				for _, word := range strings.Fields(rt) {
					if word != "code" && word != "token" && word != "id_token" {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "unsupported response_type word: " + word}})
						return
					}
				}
			}
			if len(body.Scopes) > 64 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many scopes (max 64)"}})
				return
			}
			// auth_methods was previously accepted nowhere on this resource: the
			// hosted login page reads it, but the admin API could not set it.
			if msg, ok := validateAuthMethods(body.AuthMethods); !ok {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": msg}})
				return
			}
			for _, s := range body.Scopes {
				if len(s) > 256 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "scope too long (max 256): " + s}})
					return
				}
			}

			result, err := oauthSvc.CreateClient(ctx, &service.CreateClientInput{
				TenantID:                tenantID,
				Name:                    body.Name,
				Type:                    clientType,
				GrantTypes:              body.GrantTypes,
				ResponseTypes:           body.ResponseTypes,
				RedirectURIs:            body.RedirectURIs,
				Scopes:                  body.Scopes,
				TokenEndpointAuthMethod: body.TokenEndpointAuthMethod,
				AuthMethods:             body.AuthMethods,
				Description:             body.Description,
			})
			if err != nil {
				writeInternalError(w, "CreateClient", err)
				return
			}

			// Audit: client created
			if auditPub != nil {
				actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
				ev := audit.NewEvent("oauth_client.create", "success", tenantID, actorID)
				ev.ResourceType = "oauth_client"
				if result.Client != nil {
					ev.ResourceID = result.Client.ID
				}
				auditPub.PublishAsync(ev)
			}

			writeJSON(w, http.StatusCreated, result)

		case http.MethodGet:
			// List clients with pagination support.
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 || limit > 100 {
				limit = 20
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset < 0 || offset > 100000 {
				// (#583 R28 sa-54) identity-family precedent: clamp, never raw.
				offset = 100000
			}
			clients, total, err := oauthSvc.ListClients(ctx, limit, offset)
			if err != nil {
				writeInternalError(w, "ListClients", err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"clients":     clients,
				"total":       total,
				"limit":       limit,
				"offset":      offset,
				"next_offset": offset + limit,
				"has_more":    offset+limit < total,
			})

		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
		}
	})

	// Handle individual client operations (GET/DELETE).
	mux.HandleFunc("/api/v1/oauth/clients/", func(w http.ResponseWriter, r *http.Request) { // rate-limits arm moved here (#645 R50)
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "valid X-Tenant-ID header required"}})
			return
		}

		ctx := tenant.WithContext(r.Context(), &tenant.Context{
			TenantID:       tenantID,
			IsolationLevel: tenant.IsolationShared,
		})

		clientID := r.URL.Path[len("/api/v1/oauth/clients/"):]
		if clientID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "client_id is required"}})
			return
		}

		// (#226 R90) CHOKEPOINT ownership gate for every subresource under
		// /clients/{id}/... : branding/lifecycle/versioning/usage-policy/
		// deprecation/consent-screen/events/migrate/scopes/health/analytics
		// were all keyed on the bare client_id with no tenant check (only
		// rotate-secret verified ownership), so an admin of tenant A could
		// read/overwrite tenant B's client metadata (incl. the stored
		// login/consent branding). One check here covers every subroute;
		// rotate-secret re-checks harmlessly.
		if baseID, _, found := strings.Cut(clientID, "/"); found || strings.Contains(clientID, "/") {
			clientID = baseID
		}
		if oauthSvc != nil {
			owned, ocErr := oauthSvc.GetClientForAuth(ctx, clientID)
			if ocErr != nil || owned == nil || owned.TenantID != tenantID {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "client not found"}})
				return
			}
		}

		// Sub-path: client scopes binding
		// (#226 R90 follow-up) must test the PATH, not clientID - the
		// ownership-gate base-split above already stripped any "/..." from
		// clientID, so the old Contains made this dispatch dead code.
		if strings.Contains(r.URL.Path, "/scopes") {
			handleClientScopes(w, r)
			return
		}
		// Sub-path: client branding
		if strings.HasSuffix(r.URL.Path, "/branding") {
			handleClientBranding(w, r)
			return
		}
		// Sub-path: client versioning
		if strings.HasSuffix(r.URL.Path, "/version") || strings.HasSuffix(r.URL.Path, "/versions") {
			handleClientVersioning(w, r)
			return
		}
		// Sub-path: client health
		if strings.HasSuffix(r.URL.Path, "/health") {
			handleClientHealth(w, r)
			return
		}
		// Sub-path: client lifecycle (suspend/reinstate)
		if strings.HasSuffix(r.URL.Path, "/suspend") || strings.HasSuffix(r.URL.Path, "/reinstate") {
			handleClientLifecycle(w, r)
			return
		}
		// Sub-path: usage policy
		if strings.HasSuffix(r.URL.Path, "/usage-policy") {
			handleUsagePolicy(w, r)
			return
		}
		// Sub-path: rate limits (#645 R50) - the old exact registration at
		// /client-rate-limits could never reach the handler's
		// /clients/{id}/rate-limits parsing (constant 400, dead route).
		if strings.HasSuffix(r.URL.Path, "/rate-limits") {
			handleClientRateLimits(w, r)
			return
		}
		// Sub-path: deprecation
		if strings.HasSuffix(r.URL.Path, "/deprecation") {
			handleClientDeprecation(w, r)
			return
		}
		// Sub-path: consent screen
		if strings.HasSuffix(r.URL.Path, "/consent-screen") {
			handleConsentScreen(w, r)
			return
		}
		// Sub-path: validate secret strength (#903 R37) - restores the
		// documented POST /api/v1/oauth/clients/{id}/validate-secret route.
		// The flat registration this handler used to be reachable through
		// could only ever return 400: its path parsing expects the
		// clients/{id} shape.
		if strings.HasSuffix(r.URL.Path, "/validate-secret") {
			handleValidateClientSecret(w, r)
			return
		}
		// Sub-path: secret rotation
		if strings.HasSuffix(r.URL.Path, "/rotate-secret") || strings.HasSuffix(r.URL.Path, "/secret-status") {
			handleClientSecretRotation(w, r, oauthSvc)
			return
		}
		// Sub-path: analytics
		if strings.HasSuffix(r.URL.Path, "/analytics") {
			handleClientAnalytics(w, r)
			return
		}
		// Sub-path: migrate
		if strings.HasSuffix(r.URL.Path, "/migrate") {
			handleClientMigration(w, r)
			return
		}
		// Sub-path: client lifecycle events (#176 R70) - /clients/{id}/events was
		// previously never registered (only the mis-parsing flat /client-events
		// route at the bottom of this file existed), leaving the feature dead.
		if strings.HasSuffix(r.URL.Path, "/events") {
			handleClientEvents(w, r)
			return
		}

		switch r.Method {
		case http.MethodGet:
			client, err := oauthSvc.GetClient(ctx, clientID)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "client not found"}})
				return
			}
			writeJSON(w, http.StatusOK, client)

		case http.MethodPut, http.MethodPatch:
			var update struct {
				Name                    *string   `json:"name"`
				RedirectURIs            *[]string `json:"redirect_uris"`
				GrantTypes              *[]string `json:"grant_types"`
				Scopes                  *[]string `json:"scopes"`
				Enabled                 *bool     `json:"enabled"`
				TokenEndpointAuthMethod *string   `json:"token_endpoint_auth_method"`
				AuthMethods             *[]string `json:"auth_methods"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid request body"}})
				return
			}
			// (#168 R67) the update path bypassed every write validation
			// the create path enforces (#159 R64): a stored javascript:/data:
			// redirect URI passes ValidateRedirectURI's exact-membership
			// match at authorize time and 302s straight to it (stored XSS on
			// the IdP origin); an over-long name hit the VARCHAR(100) as a
			// pgx 500 while create returned 400.
			if update.Name != nil && len(*update.Name) > 100 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "client_name too long (max 100)"}})
				return
			}
			if update.RedirectURIs != nil {
				if len(*update.RedirectURIs) > 100 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many redirect_uris (max 100)"}})
					return
				}
				// The client's type cannot change through this endpoint, so it is
				// read once, and only when a private-use URI shows up among the new
				// URIs (see checkClientRedirectURI).
				var existing *domain.OAuthClient
				typeResolved := false
				clientIsPublic := func() bool {
					if !typeResolved {
						typeResolved = true
						existing, _ = oauthSvc.GetClient(ctx, clientID)
					}
					return existing != nil && existing.IsPublic()
				}
				for _, uri := range *update.RedirectURIs {
					if len(uri) > 2048 {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "redirect_uri too long (max 2048): " + uri}})
						return
					}
					privateUse, err := domain.ValidateRedirectURI(uri)
					if err == nil && privateUse && !clientIsPublic() {
						if existing == nil {
							writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "client not found"}})
							return
						}
						err = errPrivateUsePublicOnly(uri)
					}
					if err != nil {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": err.Error()}})
						return
					}
				}
			}
			// (#782 F1 R32 completeness) the PUT/PATCH update path mirrored the
			// arrays raw - the create-side enum/caps were bypassable by updating
			// an existing client. Same enum as create (token-endpoint dispatch set).
			if update.GrantTypes != nil {
				if len(*update.GrantTypes) > 16 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many grant_types (max 16)"}})
					return
				}
				validGrants := map[string]bool{
					"authorization_code": true, "refresh_token": true, "client_credentials": true, "password": true,
					"urn:ietf:params:oauth:grant-type:device_code": true, "urn:ietf:params:oauth:grant-type:jwt-bearer": true, "urn:ietf:params:oauth:grant-type:token-exchange": true,
				}
				for _, g := range *update.GrantTypes {
					if len(g) > 128 || !validGrants[g] {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "unsupported or too long (max 128) grant_type: " + g}})
						return
					}
				}
			}
			if update.Scopes != nil {
				if len(*update.Scopes) > 64 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "too many scopes (max 64)"}})
					return
				}
				for _, sc := range *update.Scopes {
					if len(sc) > 256 {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "scope too long (max 256): " + sc}})
						return
					}
				}
			}
			upd := &service.ClientMetadataUpdate{
				Name:                    update.Name,
				TokenEndpointAuthMethod: update.TokenEndpointAuthMethod,
				Enabled:                 update.Enabled,
			}
			if update.AuthMethods != nil {
				if msg, ok := validateAuthMethods(*update.AuthMethods); !ok {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": msg}})
					return
				}
				upd.AuthMethods = *update.AuthMethods
			}
			if update.RedirectURIs != nil {
				upd.RedirectURIs = *update.RedirectURIs
			}
			if update.GrantTypes != nil {
				upd.GrantTypes = *update.GrantTypes
			}
			if update.Scopes != nil {
				upd.Scopes = *update.Scopes
			}
			updated, err := oauthSvc.UpdateClientMetadata(ctx, clientID, upd)
			if err != nil {
				writeInternalError(w, "UpdateClient", err)
				return
			}
			if auditPub != nil {
				actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
				ev := audit.NewEvent("oauth_client.update", "success", tenantID, actorID)
				ev.ResourceType = "oauth_client"
				auditPub.PublishAsync(ev)
			}
			writeJSON(w, http.StatusOK, updated)

		case http.MethodDelete:
			if err := oauthSvc.DeleteClient(ctx, clientID); err != nil {
				// (#522 R303) typed classification - the service/repo return typed
				// not_found errors (oauth_service.go:340, pg_repo.go NotFound);
				// substring matching breaks on wording drift. Mirrors :1402/:3888.
				if clientNotFound(err) {
					writeJSON(w, http.StatusNotFound, map[string]any{
						"error": map[string]string{"code": "not_found", "message": "client not found: " + clientID},
					})
				} else {
					writeInternalError(w, "DeleteClient", err)
				}
				return
			}
			// Audit: client deleted
			if auditPub != nil {
				actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
				ev := audit.NewEvent("oauth_client.delete", "success", tenantID, actorID)
				ev.ResourceType = "oauth_client"
				auditPub.PublishAsync(ev)
			}
			w.WriteHeader(http.StatusNoContent)

		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
		}
	})

	// Device Authorization Flow (RFC 8628)
	// Device authorization (RFC 8628 §3.1): three names, one handler. The
	// discovery document advertises /device_authorize, the CLI posts to the
	// RFC name /device_authorization, and /device is the name earlier clients
	// were given. They used to be two implementations with two response
	// shapes: only one carried verification_uri_complete, and that one pointed
	// at a domain the deployment does not own any more.
	deviceAuthorizeRoutes(mux, oauthSvc, func() string { return cfg.Issuer })

	// Device code approval endpoint (user visits verification_uri and enters user_code)
	mux.HandleFunc("/api/v1/oauth/device/approve", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}

		_ = r.ParseForm()

		// Codes are issued uppercase and the lookup is exact, so take what
		// the user typed in any case.
		userCode := strings.ToUpper(strings.TrimSpace(r.FormValue("user_code")))
		if userCode == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "user_code is required"}})
			return
		}

		// SECURITY: Only use X-User-ID header (set by gateway from JWT).
		userIDStr := r.Header.Get("X-User-ID")
		userID, err := uuid.Parse(userIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "valid user_id or X-User-ID header required"}})
			return
		}

		tenantID, tidErr := uuid.Parse(r.Header.Get("X-Tenant-ID"))
		if tidErr != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "valid X-Tenant-ID header required"})
			return
		}

		if err := oauthSvc.ApproveDeviceCode(userCode, userID, tenantID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "approved"})
	})

	// PAR (RFC 9126) -- Pushed Authorization Request
	mux.HandleFunc("/oauth/par", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		if err := r.ParseForm(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid form data"}})
			return
		}
		// Resolve tenant from X-Tenant-ID header (set by gateway from JWT).
		tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "valid X-Tenant-ID header required"})
			return
		}
		req := &service.PushedAuthorizationRequest{
			TenantID:            tenantID,
			ClientID:            r.Form.Get("client_id"),
			ClientSecret:        r.Form.Get("client_secret"),
			RedirectURI:         r.Form.Get("redirect_uri"),
			ResponseType:        r.Form.Get("response_type"),
			Scope:               r.Form.Get("scope"),
			State:               r.Form.Get("state"),
			Nonce:               r.Form.Get("nonce"),
			CodeChallenge:       r.Form.Get("code_challenge"),
			CodeChallengeMethod: r.Form.Get("code_challenge_method"),
		}
		resp, err := oauthSvc.PushAuthorizationRequest(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		writeJSON(w, http.StatusCreated, resp)
	})

	// Consent management
	mux.HandleFunc("/api/v1/oauth/consent/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		// (#53 R26 batch 3) Real backing: consent_records, scoped to the
		// gateway-injected identity headers (previously a hardcoded empty
		// list despite the store existing).
		userID := r.Header.Get("X-User-ID")
		tenantID := r.Header.Get("X-Tenant-ID")
		if userID == "" || tenantID == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "authentication required"}})
			return
		}
		uid, uerr := uuid.Parse(userID)
		tid, terr := uuid.Parse(tenantID)
		if uerr != nil || terr != nil || uid == uuid.Nil || tid == uuid.Nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid user or tenant id"}})
			return
		}
		if pool == nil {
			writeJSON(w, http.StatusOK, map[string]any{"consents": []any{}})
			return
		}
		rows, qerr := pool.Query(r.Context(), consentListSQL, tid, uid.String())
		if qerr != nil {
			slog.Warn("consent list query failed", "error", qerr)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to list consents"}})
			return
		}
		defer rows.Close()
		consents := []map[string]any{}
		for rows.Next() {
			var clientID string
			var scopes []string
			var grantedAt time.Time
			var expiresAt *time.Time
			var status string
			if serr := rows.Scan(&clientID, &scopes, &grantedAt, &expiresAt, &status); serr != nil {
				continue
			}
			entry := map[string]any{
				"client_id":  clientID,
				"scopes":     scopes,
				"granted_at": grantedAt,
				"status":     status,
			}
			if expiresAt != nil {
				entry["expires_at"] = expiresAt
			}
			consents = append(consents, entry)
		}
		// (#53 R28) Mid-stream failures (pg_terminate_backend / network
		// reset / ctx cancel) make rows.Next() return false early - without
		// this check the handler returned 200 with a silently truncated list.
		if err := rows.Err(); err != nil {
			slog.Warn("consent list stream failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "failed to list consents"}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"consents": consents})
	})
	mux.HandleFunc("/api/v1/oauth/consent/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/receipt") {
			handleConsentReceipt(w, r)
			return
		}
		if r.Method != http.MethodDelete {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		handleConsentRevoke(w, r, pool)
	})

	// Introspection cache config
	mux.HandleFunc("/api/v1/oauth/introspection/stats", handleIntrospectionStats)
	mux.HandleFunc("/api/v1/oauth/stats/token-binding", handleTokenBindingStats)
	mux.HandleFunc("/api/v1/oauth/scope-lifecycle", handleScopeLifecycle)
	mux.HandleFunc("/api/v1/oauth/stats/authorize-flow", handleAuthorizeFlowStats)
	mux.HandleFunc("/api/v1/oauth/stats/backchannel-logout", handleBackchannelLogoutStats)
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(oauthSvc))
	mux.HandleFunc("/api/v1/oauth/clients/onboarding", handleClientOnboarding)
	mux.HandleFunc("/api/v1/oauth/consents/dashboard", handleConsentDashboard)
	mux.HandleFunc("/api/v1/oauth/stats/token-revocation", handleTokenRevocationStats)
	mux.HandleFunc("/api/v1/oauth/dpop/config", handleDPoPConfig)
	mux.HandleFunc("/api/v1/oauth/redirect-uri-validation/config", handleRedirectURIValidationConfig)
	mux.HandleFunc("/api/v1/oauth/oidc/claim-mapping", handleOIDCClaimMapping)
	mux.HandleFunc("/api/v1/oauth/issuer/metadata", handleIssuerMetadataConfig)
	mux.HandleFunc("/api/v1/oauth/ciba/config", handleCIBAConfig)
	mux.HandleFunc("/api/v1/oauth/backchannel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
			return
		}
		_ = r.ParseForm()
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		if tenantIDStr == "" {
			tenantIDStr = r.FormValue("tenant_id")
		}
		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "valid X-Tenant-ID header or tenant_id param required"})
			return
		}
		clientID := r.FormValue("client_id")
		clientSecret := r.FormValue("client_secret")
		// (#412 R213 follow-up) merge Basic credentials like the token
		// dispatch does: confidential clients using client_secret_basic
		// (RFC 6749 §2.3.1 default) were rejected here despite valid
		// credentials - the poll arm was fixed but the initiation
		// endpoint missed the same merge.
		if clientID == "" || clientSecret == "" {
			if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Basic ") {
				if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authHeader, "Basic ")); err == nil {
					parts := strings.SplitN(string(decoded), ":", 2)
					if len(parts) == 2 {
						if clientID == "" {
							clientID = parts[0]
						}
						if clientSecret == "" {
							clientSecret = parts[1]
						}
					}
				}
			}
		}
		req := &service.BackchannelAuthRequest{
			TenantID:       tenantID,
			ClientID:       clientID,
			ClientSecret:   clientSecret,
			Scope:          r.FormValue("scope"),
			ACRValues:      r.FormValue("acr_values"),
			LoginHint:      r.FormValue("login_hint"),
			LoginHintToken: r.FormValue("login_hint_token"),
			IDTokenHint:    r.FormValue("id_token_hint"),
			BindingMessage: truncateString(r.FormValue("binding_message"), 120),
			UserCode:       r.FormValue("user_code"),
			Context:        r.FormValue("context"),
		}
		if expiryStr := r.FormValue("requested_expiry"); expiryStr != "" {
			if n, err := strconv.Atoi(expiryStr); err == nil {
				req.RequestedExpiry = n
			}
		}
		resp, err := oauthSvc.BackchannelAuthentication(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})
	mux.HandleFunc("/api/v1/oauth/jar/config", handleJARConfig)
	mux.HandleFunc("/api/v1/oauth/oidc-federation/config", handleOIDCFederationConfig)
	mux.HandleFunc("/api/v1/oauth/par/config", handlePARConfig)
	mux.HandleFunc("/api/v1/oauth/fapi-config", handleFAPIConfig(oauthSvc))
	mux.HandleFunc("/api/v1/oauth/token-rotation/config", handleTokenRotationConfig)
	mux.HandleFunc("/api/v1/oauth/client-lifecycle/config", handleClientLifecycleConfig)
	mux.HandleFunc("/api/v1/oauth/consent/config", handleConsentConfig)
	mux.HandleFunc("/api/v1/oauth/dynamic-registration/config", handleDynamicRegistrationConfig)
	mux.HandleFunc("/api/v1/agents/reviews", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			handleAgentReviewCreate(w, r)
		} else {
			handleAgentReviewList(w, r)
		}
	})
	mux.HandleFunc("/api/v1/agents/reviews/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			handleAgentReviewUpdate(w, r)
		} else {
			handleAgentReviewGet(w, r)
		}
	})
	mux.HandleFunc("/api/v1/agents/shadows", handleAgentShadows)
	mux.HandleFunc("/api/v1/agents/drift/report", handleAgentDriftReport)
	mux.HandleFunc("/api/v1/agents/", func(w http.ResponseWriter, r *http.Request) {
		// (#222 R88) in-service admin gate for the mutation subroutes
		// (scopes/status) - defense-in-depth mirroring the register gate
		// (#218), so a direct-connection caller or a future routing gap
		// cannot mutate agent registry records with a plain JWT.
		if !hasAdminScopeHeader(r) {
			// (#460 R257 sa-163) internal-API flat site -> family helper.
			writeJSONError(w, r, http.StatusForbidden, "admin scope required for agent management")
			return
		}
		// Agent scope management: POST /api/v1/agents/{id}/scopes
		if strings.HasSuffix(r.URL.Path, "/scopes") {
			agentIDStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agents/"), "/scopes")
			agentID, err := uuid.Parse(agentIDStr)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid agent_id in path"}})
				return
			}
			switch r.Method {
			case http.MethodPost, http.MethodPut:
				var body struct {
					Scopes []string `json:"scopes"`
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON body"}})
					return
				}
				if err := oauthSvc.UpdateAgentScopes(r.Context(), agentID, body.Scopes); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
					return
				}
				updated, _ := oauthSvc.GetAgentScopes(r.Context(), agentID)
				writeJSON(w, http.StatusOK, map[string]any{
					"status":    "updated",
					"agent_id":  agentIDStr,
					"scopes":    updated,
					"available": service.StandardAgentScopes,
				})
			case http.MethodGet:
				scopes, err := oauthSvc.GetAgentScopes(r.Context(), agentID)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]string{"error": "invalid_request"})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"agent_id":  agentIDStr,
					"scopes":    scopes,
					"available": service.StandardAgentScopes,
				})
			default:
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			}
			return
		}
		// Agent status update: POST /api/v1/agents/{id}/status
		if strings.HasSuffix(r.URL.Path, "/status") && r.Method == http.MethodPost {
			agentIDStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agents/"), "/status")
			agentID, err := uuid.Parse(agentIDStr)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid agent_id in path"}})
				return
			}
			var body struct {
				Status string `json:"status"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON body"}})
				return
			}
			if err := oauthSvc.UpdateAgentStatus(r.Context(), agentID, service.AgentStatus(body.Status)); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "agent_id": agentIDStr})
			return
		}
		// Agent drift detection: GET /api/v1/agents/{id}/drift
		if strings.HasSuffix(r.URL.Path, "/drift") {
			handleAgentDriftDetect(w, r)
			return
		}
		// Default: treat as drift detection for backward compat
		handleAgentDriftDetect(w, r)
	}) // /api/v1/agents/{id}/drift
	mux.HandleFunc("/api/v1/oauth/agents/", func(w http.ResponseWriter, r *http.Request) {
		// (#330 R143) in-service admin gate, mirroring the sibling
		// /api/v1/agents/ tree (#222 R88): the relay signature alone left
		// this tree reachable by any caller the gateway routes here,
		// and these are agent-governance surfaces.
		if !hasAdminScopeHeader(r) {
			writeJSONError(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		path := r.URL.Path
		if strings.HasSuffix(path, "/lifecycle") {
			handleAgentLifecycle(w, r)
		} else if strings.HasSuffix(path, "/consent") {
			handleAgentConsent(w, r)
		} else if strings.HasSuffix(path, "/behavior") {
			handleAgentBehavior(w, r)
		} else {
			writeJSONError(w, r, http.StatusNotFound, "not found")
		}
	})
	mux.HandleFunc("/api/v1/oauth/introspection/config", func(w http.ResponseWriter, r *http.Request) {
		// (#331 R144) admin gate, mirroring the sibling agents tree (#330
		// R143) and fapi config (R227): introspection config is a
		// platform-level policy surface.
		if !hasAdminScopeHeader(r) {
			writeJSONError(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		switch r.Method {
		case http.MethodGet:
			// Honest 501: the old hardcoded {30, true} was fabricated -
			// no introspection config store exists.
			writeJSONError(w, r, http.StatusNotImplemented,
				"introspection config is not implemented; this endpoint previously returned hardcoded values")
		case http.MethodPut:
			// Honest 501: the old handler discarded the decode error,
			// applied no bounds to ttl_seconds, and echoed
			// {updated:true} while persisting nothing.
			writeJSONError(w, r, http.StatusNotImplemented,
				"introspection config updates are not implemented; the previous response was a fabricated success")
		default:
			writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	// Front-channel logout
	mux.HandleFunc("/api/v1/oauth/frontchannel-logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON"}})
			return
		}
		uris, err := service.FrontChannelLogout(req.SessionID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"logout_uris": uris})
	})

	// --- AI Agent Identity (MCP Auth) ---

	// Register a new AI agent
	mux.HandleFunc("/api/v1/agents/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		// (#218 R87) agent registration is an admin operation and the
		// registry identity is NEVER body-controllable: derive tenant from
		// the gateway-verified X-Tenant-ID and owner from X-User-ID, and
		// bound allowed_scopes to a subset of the caller's own scopes
		// (wildcard rejected) - the delegationCreate pattern.
		if !hasAdminScopeHeader(r) {
			writeJSONError(w, r, http.StatusForbidden, "admin scope required to register agents")
			return
		}
		tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "valid X-Tenant-ID header required")
			return
		}
		ownerID, err := uuid.Parse(r.Header.Get("X-User-ID"))
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "valid X-User-ID header required")
			return
		}
		var req service.AgentRegistration
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON body"}})
			return
		}
		req.TenantID = tenantID   // body value ignored
		req.OwnerUserID = ownerID // body value ignored
		callerScopes := map[string]bool{}
		for _, sc := range strings.Split(r.Header.Get("X-Scopes"), ",") {
			callerScopes[strings.TrimSpace(sc)] = true
		}
		bounded := req.AllowedScopes[:0]
		for _, sc := range req.AllowedScopes {
			sc = strings.TrimSpace(sc)
			if sc == "" || sc == "*" {
				continue // wildcard never registrable
			}
			if callerScopes[sc] {
				bounded = append(bounded, sc)
			}
		}
		req.AllowedScopes = bounded
		agent, err := oauthSvc.RegisterAgent(r.Context(), &req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		writeJSON(w, http.StatusCreated, agent)
	})

	// List agents for a tenant
	mux.HandleFunc("/api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "valid X-Tenant-ID header required"}})
			return
		}
		agents, err := oauthSvc.ListAgents(r.Context(), tenantID)
		if err != nil {
			writeInternalError(w, "ListAgents", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": agents, "total": len(agents)})
	})

	// Agent token exchange (RFC 8693 with agent claims)
	mux.HandleFunc("/api/v1/agents/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		tenantID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "valid X-Tenant-ID header required"}})
			return
		}
		var body struct {
			SubjectToken string   `json:"subject_token"`
			AgentID      string   `json:"agent_id"`
			Scope        []string `json:"scope"`
			MCPServers   []string `json:"mcp_servers"`
			Audience     string   `json:"audience"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON body"}})
			return
		}
		agentID, err := uuid.Parse(body.AgentID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid agent_id"}})
			return
		}
		resp, err := oauthSvc.ExchangeAgentToken(r.Context(), &service.AgentTokenExchangeRequest{
			TenantID:       tenantID,
			SubjectToken:   body.SubjectToken,
			AgentID:        agentID,
			RequestedScope: body.Scope,
			MCPServers:     body.MCPServers,
			Audience:       body.Audience,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	// Verify an agent token
	mux.HandleFunc("/api/v1/agents/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method not allowed"}})
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid JSON body"}})
			return
		}
		claims, err := oauthSvc.VerifyAgentToken(r.Context(), body.Token)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_request", "active": "false"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"active":               true,
			"agent_id":             claims.AgentID,
			"agent_type":           claims.AgentType,
			"is_agent_token":       claims.IsAgentToken,
			"max_delegation_depth": claims.MaxDelegationDepth,
			"delegation_chain":     claims.DelegationChain,
			"mcp_servers":          claims.MCPServers,
			"sub":                  claims.Subject,
			"exp":                  claims.ExpiresAt,
		})
	})

	// OAuth scope management
	// (#627 R44) the exact-match base route was a silent empty-200 black
	// hole: the /analytics suffix arms below can never hit (analytics is
	// registered exactly on its own line). Removed; the analytics route below
	// remains the only live path.
	mux.HandleFunc("/api/v1/oauth/token-lifetime/analytics", handleTokenLifetimeAnalytics)
	mux.HandleFunc("/api/v1/oauth/audience-mismatches", handleAudienceMismatches)
	mux.HandleFunc("/api/v1/oauth/token-scope-diff", handleTokenScopeDiff)
	mux.HandleFunc("/api/v1/oauth/consents/history", handleConsentsHistory)
	mux.HandleFunc("/api/v1/oauth/stats/grant-types", handleGrantTypeStats)
	mux.HandleFunc("/api/v1/oauth/scopes/deprecations", handleScopeDeprecation)
	mux.HandleFunc("/api/v1/oauth/scopes/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/description") {
			handleScopeDescription(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/deprecate") {
			handleScopeDeprecation(w, r)
			return
		}
		if r.URL.Path == "/api/v1/oauth/scopes/deprecations" {
			handleScopeDeprecation(w, r)
			return
		}
		handleScopes(w, r)
	})

	// DPoP proof verification
	mux.HandleFunc("/api/v1/oauth/dpop/verify", handleDPoPVerify)
	mux.HandleFunc("/api/v1/oauth/token/dpop-bind", handleDPoPTokenBind)
	mux.HandleFunc("/api/v1/oauth/token/dpop-verify", handleDPoPTokenVerify)
	mux.HandleFunc("/api/v1/oauth/token-exchange-delegation", handleTokenExchangeDelegation(oauthSvc))

	// RAR (RFC 9396): consent preview for authorization_details.
	mux.HandleFunc("/api/v1/oauth/rar/consent-preview", RARConsentPreviewHandler)

	// Previously unreachable handlers -- now registered.
	mux.HandleFunc("/api/v1/oauth/client-cert", handleClientCert)
	mux.HandleFunc("/api/v1/oauth/client-events", handleClientEvents)
	// (#645 R50) moved into the /clients/ dispatcher as a /rate-limits
	// suffix arm - the exact registration here never matched the
	// handler's /clients/{id}/rate-limits parsing (dead route).
	mux.HandleFunc("/api/v1/oauth/onboarding-checklist", handleOnboardingChecklist)
	mux.HandleFunc("/api/v1/oauth/rotation-policy", handleRotationPolicy)
	mux.HandleFunc("/api/v1/oauth/scope-drift", handleScopeDrift)
	mux.HandleFunc("/api/v1/oauth/secret-compare", handleSecretCompare)
	mux.HandleFunc("/api/v1/oauth/secret-history", handleSecretHistory)
	mux.HandleFunc("/api/v1/oauth/resource-indicator", handleResourceIndicator)
	mux.HandleFunc("/api/v1/oauth/resource-allowed", handleResourceAllowed)
	mux.HandleFunc("/api/v1/oauth/token-events/stream", handleTokenEventStream)
	// /api/v1/oauth/consent/ is already registered at line ~1025 with sub-path routing
	mux.HandleFunc("/api/v1/oauth/token-families/", handleTokenFamily)
	mux.HandleFunc("/api/v1/oauth/par", handlePAR)
	mux.HandleFunc("/api/v1/oauth/par/", handlePAR)
	mux.HandleFunc("/api/v1/oauth/scopes", handleScopesI18n)
	mux.HandleFunc("/api/v1/oauth/scopes/hierarchy", handleScopeHierarchy)
	mux.HandleFunc("/api/v1/oauth/introspect/batch", func(w http.ResponseWriter, r *http.Request) {
		handleBatchIntrospect(w, r, oauthSvc)
	})
	mux.HandleFunc("/api/v1/oauth/consent/analytics", handleConsentAnalytics)
	mux.HandleFunc("/api/v1/oauth/consent/admin-override", handleConsentAdminOverride)
	mux.HandleFunc("/api/v1/oauth/tokens/validate-audience", handleValidateAudience)
	// Note: /api/v1/oauth/clients/ sub-paths (branding, suspend, etc.) are handled
	// by the first /api/v1/oauth/clients/ handler registered above (line ~831).
	// Additional sub-paths not covered there are registered with distinct prefixes:
	mux.HandleFunc("/api/v1/oauth/token/claims", handleTokenClaims)
	mux.HandleFunc("/api/v1/oauth/scope-delegation", handleScopeDelegation)
	mux.HandleFunc("/api/v1/oauth/analytics/summary", handleAnalyticsSummary)
	mux.HandleFunc("/api/v1/oauth/grant-flows", handleGrantFlows)
	mux.HandleFunc("/api/v1/oauth/scopes/resolve-dependencies", handleResolveDependencies)
	mux.HandleFunc("/api/v1/oauth/token-entropy", handleTokenEntropy)

	// JWKS key rotation
	mux.HandleFunc("/api/v1/oauth/jwks/rotate", func(w http.ResponseWriter, r *http.Request) {
		handleJWKSRotateWithKP(w, r, rotatingKP)
	})
	mux.HandleFunc("/api/v1/oauth/jwks/rotation-status", func(w http.ResponseWriter, r *http.Request) {
		handleJWKSRotationStatusWithKP(w, r, rotatingKP)
	})
	// Device Authorization (RFC 8628): the verify (approve / deny) endpoint.
	// The authorization request itself is registered with the other device
	// routes above.
	mux.HandleFunc("/api/v1/oauth/device/verify", handleDeviceVerify(oauthSvc))

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		// SECURITY: Check DB connectivity so K8s stops routing traffic when DB is down.
		if pool != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := pool.Ping(ctx); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "error": "database unavailable"})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	return mux
}

// samlMetadata generates a minimal SAML 2.0 IdP metadata XML.
func samlMetadata(entityID, issuer string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<EntityDescriptor xmlns="urn:oasis:names:tc:SAML:2.0:metadata" entityID="%s">
  <IDPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol">
    <KeyDescriptor use="signing">
      <KeyInfo xmlns="http://www.w3.org/2000/09/xmldsig#">
        <KeyName>%s</KeyName>
      </KeyInfo>
    </KeyDescriptor>
    <NameIDFormat>urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress</NameIDFormat>
    <SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" Location="%s/saml/sso"/>
    <SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST" Location="%s/saml/sso"/>
  </IDPSSODescriptor>
</EntityDescriptor>`, entityID, issuer, issuer, issuer)
	// (#1000 R77) SingleLogoutService removed: the endpoint behind it only
	// fabricated a success confirmation - advertising a capability that
	// does not exist fed federated SPs a false logout contract.
}

// injectTenantContext extracts the tenant ID from the X-Tenant-ID header
// (or tenant_id query param) and returns a context with the tenant attached.
func injectTenantContext(r *http.Request) (context.Context, error) {
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		tenantIDStr = r.URL.Query().Get("tenant_id")
	}
	// SECURITY (R26 P0): removed DEFAULT_TENANT_ID env fallback --
	// it allowed DCR clients without X-Tenant-ID to land in the
	// default tenant, bypassing isolation. Callers must provide
	// X-Tenant-ID header or tenant_id query param.
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		return nil, fmt.Errorf("invalid tenant_id: %s", tenantIDStr)
	}
	return tenant.WithContext(r.Context(), &tenant.Context{TenantID: tenantID}), nil
}

// tcTenantID extracts the tenant UUID from a context injected by
// injectTenantContext (#1008 R81); unparseable/absent contexts yield
// uuid.Nil, which never matches the DCR allowlist (fail-closed).
func tcTenantID(ctx context.Context) uuid.UUID {
	tc, err := tenant.FromContext(ctx)
	if err != nil || tc == nil {
		return uuid.Nil
	}
	return tc.TenantID
}

// introspectRequestAuthenticated verifies RFC 7662 §2.1 client authentication
// for the introspection endpoint:
//  1. HTTP Basic auth (client_id:client_secret) -- verified against the registry
//  2. Form-encoded client_id + client_secret -- verified against the registry
//  3. Bearer token -- must itself be an active token (resource servers may
//     introspect using their own access token without a registered client)
//
// Credential-based methods require the X-Tenant-ID header so the client can be
// looked up in its tenant. Previously this only checked credential *presence*,
// which let any non-empty client_id/client_secret pair through.
func introspectRequestAuthenticated(oauthSvc *service.OAuthService, r *http.Request) bool {
	// Method 1: HTTP Basic auth
	if clientID, clientSecret, ok := r.BasicAuth(); ok && clientID != "" && clientSecret != "" {
		return authenticateIntrospectClient(oauthSvc, r, clientID, clientSecret)
	}

	// Method 2: Form-encoded client credentials
	if clientID, clientSecret := r.FormValue("client_id"), r.FormValue("client_secret"); clientID != "" && clientSecret != "" {
		return authenticateIntrospectClient(oauthSvc, r, clientID, clientSecret)
	}

	// Method 3: Bearer token (RFC 6750) -- must be an active token issued
	// to this AS or a registered resource server. SECURITY: Don't allow any
	// arbitrary active token to introspect other tokens (RFC 7662 §2.1).
	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if token == "" {
			return false
		}
		resp := oauthSvc.IntrospectTokenCached(token)
		if resp == nil || !resp.Active {
			return false
		}
		// SECURITY: Only allow tokens explicitly minted for introspection
		// or resource-server access. Regular user access tokens (aud=ggid)
		// must NOT be able to introspect other users' tokens (RFC 7662 §2.1).
		return resp.Aud == "introspection"
	}

	return false
}

// introspectCallerTenantID returns the tenant binding of the authenticated
// introspection caller: for Basic/form client auth it is the X-Tenant-ID the
// credentials were verified against; for Bearer auth it is the bearer
// token's own tenant. Empty when no binding can be established.
func introspectCallerTenantID(oauthSvc *service.OAuthService, r *http.Request) string {
	if extractAuthClientID(r) != "" {
		return r.Header.Get("X-Tenant-ID")
	}
	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if resp := oauthSvc.IntrospectTokenCached(token); resp != nil && resp.Active {
			return resp.TenantID
		}
	}
	return ""
}

// maskIntrospectIfCrossTenant enforces the (#71 R33) caller binding: an
// authenticated client may only introspect tokens from its OWN tenant.
// Cross-tenant lookups return {"active": false} (RFC 7662 pattern for
// unauthorized introspection) instead of disclosing another tenant's
// session/role metadata. Returns true when the result was masked.
func maskIntrospectIfCrossTenant(oauthSvc *service.OAuthService, r *http.Request, result *service.IntrospectionResponse) bool {
	if result == nil || !result.Active || result.TenantID == "" {
		return false
	}
	if ct := introspectCallerTenantID(oauthSvc, r); ct != "" && result.TenantID != ct {
		return true
	}
	return false
}

// extractAuthClientID extracts the client_id used for authentication from
// either Basic auth or form-encoded client_id.
func extractAuthClientID(r *http.Request) string {
	if clientID, _, ok := r.BasicAuth(); ok && clientID != "" {
		return clientID
	}
	if clientID := r.FormValue("client_id"); clientID != "" {
		return clientID
	}
	return ""
}

// authenticateIntrospectClient verifies client credentials against the client
// registry in the tenant identified by the X-Tenant-ID header.
func authenticateIntrospectClient(oauthSvc *service.OAuthService, r *http.Request, clientID, clientSecret string) bool {
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil || tenantID == uuid.Nil {
		return false
	}
	ctx := tenant.WithContext(r.Context(), &tenant.Context{TenantID: tenantID})
	return oauthSvc.AuthenticateClient(ctx, clientID, clientSecret) == nil
}

// overrideDiscoveryIssuer replaces the internal issuer URL in the OIDC discovery
// config with the public-facing URL derived from the request's forwarded headers.
// This ensures clients see the correct public endpoints when the service runs
// behind a reverse proxy or gateway.
func overrideDiscoveryIssuer(config *domain.OIDCDiscoveryConfig, r *http.Request) {
	// Determine the public scheme.
	scheme := r.Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}

	// (#342 R158) Trust ONLY X-Forwarded-Host from the reverse proxy/gateway:
	// the gateway strips client-supplied X-Forwarded-Host (R89) and forwards
	// the raw client Host verbatim, so the old r.Host fallback let any
	// unauthenticated request rewrite the issuer + all endpoint URLs to an
	// attacker-chosen host. Behind the gateway X-Forwarded-Host is empty and
	// the configured issuer is served untouched; a trusted proxy that sets
	// it still gets correct multi-domain behavior.
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		return // nothing trusted to override with
	}

	// (#342 R158) Never override an explicitly configured public issuer
	// (helm/terraform set OAUTH_ISSUER; the old unconditional branch
	// clobbered it on every response). Only internal/dev-default issuers
	// adapt to the forwarded host.
	if !shouldOverrideIssuer(config.Issuer) {
		return
	}

	publicURL := scheme + "://" + host
	originalIssuer := config.Issuer
	if publicURL == originalIssuer {
		return // already correct
	}

	config.Issuer = publicURL
	config.AuthorizationEndpoint = strings.Replace(config.AuthorizationEndpoint, originalIssuer, publicURL, 1)
	config.TokenEndpoint = strings.Replace(config.TokenEndpoint, originalIssuer, publicURL, 1)
	config.UserInfoEndpoint = strings.Replace(config.UserInfoEndpoint, originalIssuer, publicURL, 1)
	config.JwksURI = strings.Replace(config.JwksURI, originalIssuer, publicURL, 1)
	config.RevocationEndpoint = strings.Replace(config.RevocationEndpoint, originalIssuer, publicURL, 1)
	config.IntrospectionEndpoint = strings.Replace(config.IntrospectionEndpoint, originalIssuer, publicURL, 1)
	if config.CheckSessionIFrame != "" {
		config.CheckSessionIFrame = strings.Replace(config.CheckSessionIFrame, originalIssuer, publicURL, 1)
	}
	if config.EndSessionEndpoint != "" {
		config.EndSessionEndpoint = strings.Replace(config.EndSessionEndpoint, originalIssuer, publicURL, 1)
	}
}

// shouldOverrideIssuer returns true when the issuer URL looks like an internal
// address (localhost, 127.x, 10.x, 172.16-31.x, 192.168.x, or a bare :port).
func shouldOverrideIssuer(issuer string) bool {
	if issuer == "" {
		return true
	}
	lower := strings.ToLower(issuer)
	if strings.Contains(lower, "localhost") {
		return true
	}
	if strings.Contains(lower, "127.0.0.1") {
		return true
	}
	if strings.Contains(lower, "192.168.") {
		return true
	}
	if strings.Contains(lower, "10.") {
		return true
	}
	// 172.16.0.0 – 172.31.255.255
	if strings.Contains(lower, "172.") {
		return true
	}
	// Bare port like :9005 without a hostname
	if strings.HasPrefix(lower, "http://:") || strings.HasPrefix(lower, "https://:") {
		return true
	}
	return false
}

// redisAdapter wraps *redis.Client to satisfy the service.RedisCmdable interface.
type redisAdapter struct {
	rdb *redis.Client
}

func (a *redisAdapter) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	return a.rdb.Set(ctx, key, value, ttl).Err()
}

func (a *redisAdapter) SetNX(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	return a.rdb.SetNX(ctx, key, value, ttl).Result()
}

func (a *redisAdapter) Get(ctx context.Context, key string) (string, error) {
	return a.rdb.Get(ctx, key).Result()
}

func (a *redisAdapter) GetDel(ctx context.Context, key string) (string, error) {
	return a.rdb.GetDel(ctx, key).Result()
}

func (a *redisAdapter) Del(ctx context.Context, key string) error {
	return a.rdb.Del(ctx, key).Err()
}

func (a *redisAdapter) ZAdd(ctx context.Context, key string, score float64, member string) error {
	return a.rdb.ZAdd(ctx, key, redis.Z{Score: score, Member: member}).Err()
}

// truncateString limits a string to maxLen characters.
// sanitizeRedirectURL validates and sanitizes a redirect URL.
// Only allows relative paths or same-host URLs to prevent open redirect attacks.
func sanitizeRedirectURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "/"
	}
	// Allow relative URLs (no host).
	if u.Host == "" && (u.Scheme == "http" || u.Scheme == "https") {
		return rawURL
	}
	// Block absolute URLs to external hosts -- redirect to home instead.
	if u.Host != "" {
		return "/"
	}
	return rawURL
}

func truncateString(s string, maxLen int) string {
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"marshal failed"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(code)
	w.Write(data)
}

// writeInternalError logs the actual error and returns a sanitized 500 response.
// Never expose internal error details to the HTTP client.
func writeInternalError(w http.ResponseWriter, op string, err error) {
	slog.Error("internal error", "operation", op, "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "internal", "message": "internal server error"}})
}

// extractBearerToken extracts the token from an "Authorization: Bearer <token>" header.
func extractBearerToken(authHeader string) string {
	if authHeader == "" {
		return ""
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

// loadOrCreateKeyProvider loads RSA keys from disk, or generates them if missing.
// This shares the same key files as the Auth Service (configs/rsa_private.pem).
func loadOrCreateKeyProvider(privPath, pubPath string) (*keyProvider, error) {
	priv, err := loadOrCreatePrivateKey(privPath)
	if err != nil {
		return nil, fmt.Errorf("private key: %w", err)
	}
	pub := &priv.PublicKey
	kid := computeKID(pub)

	// Try to load public key from file for JWKS verification.
	if _, err := os.Stat(pubPath); err == nil {
		loadedPub, err := loadPublicKey(pubPath)
		if err == nil {
			pub = loadedPub
		}
	}

	return &keyProvider{priv: priv, pub: pub, kid: kid}, nil
}

// loadOrCreatePrivateKey mirrors Auth Service's pattern: load if exists, generate if not.
func loadOrCreatePrivateKey(path string) (*rsa.PrivateKey, error) {
	if data, err := os.ReadFile(path); err == nil {
		return parsePrivateKeyPEM(data)
	}
	// Generate new 2048-bit RSA key.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	// Write to disk so Auth Service can also read it.
	_ = os.MkdirAll("configs", 0o700)
	data := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, fmt.Errorf("write private key: %w", err)
	}
	// Also write the public key for JWKS.
	pubPath := path
	if len(pubPath) > len("private.pem") && pubPath[len(pubPath)-11:] == "private.pem" {
		pubPath = pubPath[:len(pubPath)-11] + "public.pem"
	} else {
		pubPath = "configs/rsa_public.pem"
	}
	pubBytes, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal public key: %w", err)
	}
	pubData := pem.EncodeToMemory(&pem.Block{
		Type:  "PUBLIC KEY",
		Bytes: pubBytes,
	})
	_ = os.WriteFile(pubPath, pubData, 0o644)
	log.Printf("Generated new RSA key pair: %s + %s", path, pubPath)
	return key, nil
}

func parsePrivateKeyPEM(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("failed to decode PEM block")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		keyAny, err2 := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err2 != nil {
			return nil, fmt.Errorf("parse private key: %w (pkcs8: %w)", err, err2)
		}
		rsaKey, ok := keyAny.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("key is not RSA")
		}
		return rsaKey, nil
	}
	return key, nil
}

func loadPublicKey(path string) (*rsa.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("failed to decode PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		// Try PKCS1
		rsaPub, err2 := x509.ParsePKCS1PublicKey(block.Bytes)
		if err2 != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		return rsaPub, nil
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("key is not RSA")
	}
	return rsaPub, nil
}

func computeKID(pub *rsa.PublicKey) string {
	data, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(data)
	return fmt.Sprintf("%x", h[:8])
}

// Suppress unused imports.
var (
	_ = domain.ClientTypeConfidential
	_ = big.NewInt
)

// buildIdP constructs a SAML IdentityProvider from the OAuth server config.
// The signing key is resolved from file mounts or the persisted sys_config
// entry so SP trust survives restarts.
// validateSPRegistration checks that the requesting SP (entityID + ACS URL
// pair) is registered in the saml_service_providers allowlist.
// SECURITY (#2): fail closed - nil pool, DB error, or empty inputs all
// return false, so no signed assertion is ever produced for an unverified SP.
// truncateForLog caps an attacker-controlled string before structured
// logging to prevent log-flood amplification (#5). Rune-safe (#9): backs
// off to a rune boundary so multi-byte characters are not split.
func truncateForLog(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "...(truncated)"
}

// validateSPRegistration checks that the requesting SP (entityID + ACS URL
// pair) is registered in the saml_service_providers allowlist.
// SECURITY (#2): fail closed - nil pool, DB error, or empty inputs never
// validate, so no signed assertion is ever produced for an unverified SP.
// (#8) returns a distinct error for infrastructure failures (nil pool, DB
// error) so callers can answer 503 instead of a misleading 400.
func validateSPRegistration(ctx context.Context, pool *pgxpool.Pool, entityID, acsURL string) (bool, error) {
	if entityID == "" || acsURL == "" {
		return false, nil
	}
	// SECURITY (#5): reject oversized values before shipping them to the
	// DB as bind params (registered values are capped by migration 055).
	if len(entityID) > 1024 || len(acsURL) > 2048 {
		return false, nil
	}
	if pool == nil {
		return false, errors.New("no database pool configured")
	}
	var n int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM saml_service_providers WHERE entity_id = $1 AND acs_url = $2 AND status = 'active'`,
		entityID, acsURL).Scan(&n); err != nil {
		slog.Error("SAML SP registry lookup failed (fail closed)", "error", err)
		return false, fmt.Errorf("registry lookup: %w", err)
	}
	return n > 0, nil
}

// cachedSAMLIdP (#953 R57) returns an IdP provider that resolves the signing
// key exactly once per process. Previously every /saml/idp/* request ran
// buildIdP -> loadSAMLSigningKey: file reads + one sys_config DB round trip
// per request, and on the degraded pool==nil path an RSA-2048 keygen under
// samlKeyMu per request — a cold-start lock on an unauthenticated surface
// that wedged all SAML traffic (sa-94).
func cachedSAMLIdP(cfg *conf.Config, pool *pgxpool.Pool) func() *saml.IdentityProvider {
	var once sync.Once
	var idp *saml.IdentityProvider
	return func() *saml.IdentityProvider {
		once.Do(func() { idp = buildIdP(cfg, pool) })
		return idp
	}
}

func buildIdP(cfg *conf.Config, pool *pgxpool.Pool) *saml.IdentityProvider {
	privKey, certDER := loadSAMLSigningKey(cfg, pool)

	return &saml.IdentityProvider{
		EntityID: cfg.Issuer + "/saml/idp/metadata",
		SSOURL:   cfg.Issuer + "/saml/idp/sso",
		// (#1000 R77) SLOURL left empty: no SLO implementation exists (the
		// /saml/idp/slo endpoint answers an honest 501 and the session-index
		// registry it would need is future work), so GenerateIdPMetadata
		// omits the SingleLogoutService element instead of advertising a
		// fabricated logout capability to federated SPs.
		PrivateKey:  privKey,
		Certificate: certDER,
	}
}

// loadSAMLSigningKey resolves the SAML IdP RSA signing key and certificate:
//  1. SAML_IDP_KEY_PATH + SAML_IDP_CERT_PATH files (K8s secret mounts)
//  2. sys_config "saml_idp_signing" {private_key_pem, cert_pem} (persisted)
//  3. Generate a new key + self-signed cert and persist to sys_config
//
// Falls back to an ephemeral key (with a loud warning) only when no DB is
// available. An ephemeral key breaks SP trust on every restart.
// samlKeyMu (#501 R288) serializes the generate-and-persist cold-start path
// of loadSAMLSigningKey so concurrent first requests cannot each mint a
// different SAML IdP signing key.
var samlKeyMu sync.Mutex

func loadSAMLSigningKey(cfg *conf.Config, pool *pgxpool.Pool) (*rsa.PrivateKey, []byte) {
	// 1. File mounts (K8s secrets).
	keyPath, certPath := os.Getenv("SAML_IDP_KEY_PATH"), os.Getenv("SAML_IDP_CERT_PATH")
	if keyPath != "" && certPath != "" {
		keyData, kerr := os.ReadFile(keyPath)
		certData, cerr := os.ReadFile(certPath)
		if kerr == nil && cerr == nil {
			if key, err := jwt.ParseRSAPrivateKeyFromPEM(keyData); err == nil {
				if block, _ := pem.Decode(certData); block != nil {
					slog.Info("SAML IdP signing key loaded from files", "key_path", keyPath)
					return key, block.Bytes
				}
			}
		}
		slog.Warn("SAML_IDP_KEY_PATH/CERT_PATH set but unreadable, falling through", "key_err", kerr, "cert_err", cerr)
	}

	// 2. Persisted in sys_config.
	if pool != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var configJSON string
		err := pool.QueryRow(ctx,
			`SELECT value::text FROM sys_config WHERE key = 'saml_idp_signing'`).Scan(&configJSON)
		if err == nil {
			var stored struct {
				PrivateKeyPEM string `json:"private_key_pem"`
				CertPEM       string `json:"cert_pem"`
			}
			if json.Unmarshal([]byte(configJSON), &stored) == nil && stored.PrivateKeyPEM != "" {
				if key, kerr := jwt.ParseRSAPrivateKeyFromPEM([]byte(stored.PrivateKeyPEM)); kerr == nil {
					if block, _ := pem.Decode([]byte(stored.CertPEM)); block != nil {
						slog.Info("SAML IdP signing key loaded from sys_config")
						return key, block.Bytes
					}
				}
			}
			slog.Warn("saml_idp_signing present but invalid, generating a new key")
		}

		// 3. Generate and persist so restarts keep SP trust.
		// (#501 R288) This whole generate+persist block now runs under
		// samlKeyMu: two concurrent cold-start requests previously each
		// generated their own RSA key; the loser's INSERT was silently
		// dropped by DO NOTHING yet it kept signing with its LOCAL key -
		// assertions that fail SP validation after the next restart.
		// On conflict we re-read the winner's row and return THAT key.
		samlKeyMu.Lock()
		defer samlKeyMu.Unlock()
		// (#817 R45) the 5s ctx was created BEFORE Lock(): contenders queued
		// on the mutex burned their budget, then found the ctx expired inside
		// the critical section - the re-read failed, a fresh local key was
		// generated, the INSERT failed too, and the UNPERSISTED key was
		// returned (the exact #501 R288 key-divergence the lock exists to
		// prevent). Fresh budget per lock acquisition.
		lctx, lcancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer lcancel()
		var existing string
		if err := pool.QueryRow(lctx,
			`SELECT value::text FROM sys_config WHERE key = 'saml_idp_signing'`).Scan(&existing); err == nil {
			var stored struct {
				PrivateKeyPEM string `json:"private_key_pem"`
				CertPEM       string `json:"cert_pem"`
			}
			if json.Unmarshal([]byte(existing), &stored) == nil && stored.PrivateKeyPEM != "" {
				if key, kerr := jwt.ParseRSAPrivateKeyFromPEM([]byte(stored.PrivateKeyPEM)); kerr == nil {
					if block, _ := pem.Decode([]byte(stored.CertPEM)); block != nil {
						return key, block.Bytes
					}
				}
			}
		}
		key, kerr := rsa.GenerateKey(rand.Reader, 2048)
		if kerr == nil {
			certDER := generateSelfSignedCert(key)
			keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
			certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
			payload, _ := json.Marshal(map[string]string{
				"private_key_pem": string(keyPEM),
				"cert_pem":        string(certPEM),
			})
			if _, err := pool.Exec(lctx, `
				INSERT INTO sys_config (key, value) VALUES ('saml_idp_signing', $1)
				ON CONFLICT (key) DO NOTHING`, string(payload)); err != nil {
				// (#817 R45) persist failure must fall through to the loud
				// ephemeral fallback, NEVER return this local key: another
				// process may own the row and assertions signed with an orphan
				// key fail SP validation after restart (#501 class).
				slog.Error("failed to persist SAML IdP signing key; falling back to ephemeral key", "error", err)
			} else {
				slog.Info("SAML IdP signing key generated and persisted to sys_config")
				return key, certDER
			}
		}
	}

	// Ephemeral fallback -- SP trust breaks on restart. Loud warning.
	slog.Warn("SAML IdP using EPHEMERAL signing key -- configure SAML_IDP_KEY_PATH/SAML_IDP_CERT_PATH or provide DB access for persistence")
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	return key, generateSelfSignedCert(key)
}

// generateSelfSignedCert creates a DER-encoded self-signed certificate for
// SAML IdP signing (10-year validity, digitalSignature key usage).
func generateSelfSignedCert(key *rsa.PrivateKey) []byte {
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "GGID SAML IdP", Organization: []string{"GGID"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	certDER, _ := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	return certDER
}

// parseAuthnRequest extracts the SP EntityID, ACS URL, and request ID from a SAML AuthnRequest XML.
func parseAuthnRequest(rawXML []byte) (entityID, acsURL, requestID string) {
	str := string(rawXML)

	// Extract ID attribute
	if idx := strings.Index(str, `ID="`); idx >= 0 {
		start := idx + 4
		if end := strings.Index(str[start:], `"`); end >= 0 {
			requestID = str[start : start+end]
		}
	}

	// Extract Issuer element (SP EntityID)
	if start := strings.Index(str, "<saml:Issuer>"); start >= 0 {
		start += 14
		if end := strings.Index(str[start:], "</saml:Issuer>"); end >= 0 {
			entityID = str[start : start+end]
		}
	} else if start := strings.Index(str, "<Issuer>"); start >= 0 {
		start += 8
		if end := strings.Index(str[start:], "</Issuer>"); end >= 0 {
			entityID = str[start : start+end]
		}
	}

	// Extract AssertionConsumerServiceURL
	if idx := strings.Index(str, `AssertionConsumerServiceURL="`); idx >= 0 {
		start := idx + 29
		if end := strings.Index(str[start:], `"`); end >= 0 {
			acsURL = str[start : start+end]
		}
	}

	return entityID, acsURL, requestID
}

// writeJSONError writes a standard JSON error response.
func writeJSONError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	code := "internal"
	switch status {
	case http.StatusBadRequest:
		code = "invalid_argument"
	case http.StatusUnauthorized:
		code = "unauthenticated"
	case http.StatusForbidden:
		code = "permission_denied"
	case http.StatusNotFound:
		code = "not_found"
	case http.StatusConflict:
		code = "already_exists"
	case http.StatusTooManyRequests:
		// (#460 R252) vocabulary alignment: auth (httpStatusToCode ->
		// ErrResourceExhausted) and all six gateway rate-limit middleware
		// already emit resource_exhausted; oauth was the outlier.
		code = "resource_exhausted"
	}
	// (#460 R257 sa-163) request_id correlation: envelope gains the
	// request_id field + X-Request-ID header, matching the gateway
	// WriteError family (pkg/middleware.RequestID is the upstream source;
	// gateway-injected X-Request-ID covers proxied paths).
	id := middleware.FromContext(r.Context())
	if id == "" {
		// (#554 E4 R318) raw header echo on chain-escaping routes - clamp
		// with the same printable-ASCII/128-byte rule as the mounted
		// middleware (bad values regenerate, they are not reflected);
		// absent stays absent so the plain-envelope path is kept.
		if v := r.Header.Get("X-Request-ID"); v != "" {
			id = middleware.SanitizeRequestID(v)
		}
	}
	if id != "" {
		w.Header().Set("X-Request-ID", id)
		writeJSON(w, status, map[string]any{
			"error": map[string]string{"code": code, "message": msg, "request_id": id},
		})
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}

// dpopUsedJTIs tracks consumed DPoP proof IDs (jti) within the freshness
// window. LoadOrStore makes the check-and-record atomic (R8 P1).
var dpopUsedJTIs sync.Map // jti string -> expiry time.Time

func consumeDPoPJTI(jti string) bool {
	now := time.Now()
	// (#881 R74) sweep only at cap (dpop_token_bind.go canon): counting
	// stops at cap+1, so steady state is O(1) and an attacker inflating
	// unique jtis hits one bounded sweep instead of O(n) per request.
	n := 0
	dpopUsedJTIs.Range(func(_, _ any) bool { n++; return n < dpopCacheCap+1 })
	if n >= dpopCacheCap {
		dpopUsedJTIs.Range(func(k, v any) bool {
			if exp, ok := v.(time.Time); ok && now.After(exp) {
				dpopUsedJTIs.Delete(k)
			}
			return true
		})
	}
	_, loaded := dpopUsedJTIs.LoadOrStore(jti, now.Add(6*time.Minute))
	return !loaded
}

// consentSecret is a HMAC key for signing one-time consent tokens.
// In production this should come from configuration; this fallback prevents
// silent bypass when unset.
// extractUserIDForConsent returns the user ID from the gateway-verified X-User-ID header.
func extractUserIDForConsent(r *http.Request) string {
	return r.Header.Get("X-User-ID")
}

// consentTTL is the maximum age of a consent token before it expires.
const consentTTL = 5 * time.Minute

// usedConsentTokens tracks consumed consent tokens to enforce one-time use.
var usedConsentTokens sync.Map // token string -> expiry time.Time

// consentRdb is set when Redis is available, enabling cross-instance consent token replay prevention.
var consentRdb *redis.Client

// consentSecret returns the HMAC key for consent tokens.
// SECURITY: fail-closed -- returns nil if GGID_INTERNAL_SECRET is not set.
func consentSecret() []byte {
	s := os.Getenv("GGID_INTERNAL_SECRET")
	if s == "" {
		return nil
	}
	return []byte(s)
}

// issueConsentToken creates a signed HMAC token encoding client+user+scope
// so that consent cannot be forged or replayed across users/clients.
func issueConsentToken(clientID, userID, scope string) string {
	secret := consentSecret()
	if secret == nil {
		return "" // caller must handle empty token as error
	}
	expiresAt := time.Now().Add(consentTTL).Unix()
	payload := fmt.Sprintf("%s|%s|%s|%d", clientID, userID, scope, expiresAt)
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(h.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sig
}

// validateConsentToken verifies the HMAC signature and payload consistency.
func validateConsentToken(token, clientID, userID, scope string) bool {
	secret := consentSecret()
	if secret == nil {
		return false // fail-closed without configured secret
	}
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	expectedMAC, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	h := hmac.New(sha256.New, secret)
	h.Write(payloadBytes)
	if !hmac.Equal(h.Sum(nil), expectedMAC) {
		return false
	}
	// Verify payload matches the current request.
	fields := strings.Split(string(payloadBytes), "|")
	if len(fields) < 4 {
		return false
	}
	if fields[0] != clientID || fields[1] != userID || fields[2] != scope {
		return false
	}
	// P2: TTL check -- reject expired tokens.
	expiresAt, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return false
	}
	if time.Now().Unix() >= expiresAt {
		return false
	}
	// P2: One-time use -- reject replayed consent tokens.
	// Use Redis SetNX for cross-instance replay prevention in multi-replica deployments.
	ttl := time.Until(time.Unix(expiresAt, 0))
	if ttl > 0 && consentRdb != nil {
		consentKey := fmt.Sprintf("oauth:used_consent:%s", token)
		set, err := consentRdb.SetNX(context.Background(), consentKey, "1", ttl).Result()
		if err != nil || !set {
			return false // already used or error = replay
		}
		return true
	}
	// Fallback: in-process sync.Map (single-instance mode).
	// (#881 R74) sweep only at cap (same canon as consumeDPoPJTI): the
	// unconditional per-request sweep was O(n) self-amplification.
	now := time.Now()
	n := 0
	usedConsentTokens.Range(func(_, _ any) bool { n++; return n < dpopCacheCap+1 })
	if n >= dpopCacheCap {
		usedConsentTokens.Range(func(k, v any) bool {
			if exp, ok := v.(time.Time); ok && now.After(exp) {
				usedConsentTokens.Delete(k)
			}
			return true
		})
	}
	_, loaded := usedConsentTokens.LoadOrStore(token, time.Unix(expiresAt, 0))
	return !loaded
}

// oauthRelayWhitelist lists the paths served WITHOUT the gateway relay
// signature: health/metrics probes plus the OIDC/SAML protocol endpoints
// that envoy/nginx front directly to this service. Admin surfaces live
// under /api/v1/oauth/* and MUST stay relay-gated - regression-tested in
// r233_oauth_relay_wiring_test.go.
var oauthRelayWhitelist = []string{
	"/healthz", "/health", "/metrics", "/readyz",
	"/oauth/", "/.well-known/", "/saml/",
}

// Dynamic Client Registration (RFC 7591)

// handleDCRRegister serves RFC 7591 dynamic client registration.
// Extracted from an inline closure for testability (#310 R127); the six
// DCR security knobs are enforced here.
func handleDCRRegister(svc *service.OAuthService, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]string{"code": "method_not_allowed", "message": "method_not_allowed"}})
		return
	}
	var req service.DynamicRegistrationRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "invalid request body"}})
		return
	}
	// Inject tenant context from header or query param.
	ctx, err := injectTenantContext(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "request validation failed"})
		return
	}
	// (#310 R127) the six-knob DCR security config previously had zero
	// consumers - 'open registration disabled' did nothing on this
	// unauthenticated endpoint. Enforce it here.
	cfg := getDynamicRegistrationConfig()
	if !cfg.AllowOpenRegistration {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "operation_not_allowed", "error_description": "dynamic client registration is disabled on this server"})
		return
	}
	// (#1008 R81) tenant allowlist - see the /api/v1/oauth/register alias.
	if !dcrTenantAllowed(cfg, tcTenantID(ctx)) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid_tenant", "error_description": "tenant is not permitted for dynamic client registration"})
		return
	}
	if cfg.MaxRedirectURIs > 0 && len(req.RedirectURIs) > cfg.MaxRedirectURIs {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": "too many redirect_uris"})
		return
	}
	if cfg.RequireSoftwareStatement && req.SoftwareID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": "software_statement (software_id) is required"})
		return
	}
	// Metadata URI family gets the same scheme check redirect_uris have
	// (javascript:/data: logo_uri = consent-page phishing vector).
	validateDCRURI := func(uri string) bool {
		if uri == "" {
			return true
		}
		parsed, perr := url.Parse(uri)
		return perr == nil && (parsed.Scheme == "http" || parsed.Scheme == "https")
	}
	for _, m := range []struct {
		field, uri string
		enabled    bool
	}{
		{"client_uri", req.ClientURI, cfg.ClientURIValidation},
		{"logo_uri", req.LogoURI, cfg.LogoURIValidation},
		{"policy_uri", req.PolicyURI, true},
		{"tos_uri", req.TosURI, true},
		{"jwks_uri", req.JwksURI, true},
	} {
		if m.enabled && !validateDCRURI(m.uri) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": m.field + " must use http or https scheme"})
			return
		}
	}
	result, err := svc.DynamicClientRegister(ctx, &req)
	if err != nil {
		// (#311 R128) classify instead of swallowing: validation errors are
		// 400s, everything else (secret-hash, raw repo/PG failure) is a 5xx
		// with a log line - a DB outage must not surface as a silent 400.
		if ggErr, ok := pkgerros.AsGGIDError(err); ok && ggErr.Code == pkgerros.ErrInvalidArgument {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata", "error_description": ggErr.Message})
			return
		}
		slog.Error("DCR: dynamic client registration failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "registration temporarily unavailable"})
		return
	}
	// RFC 7591: public clients (token_endpoint_auth_method=none) must not receive a client_secret.
	if req.TokenEndpointAuthMethod == "none" {
		result.ClientSecret = ""
	}
	writeJSON(w, http.StatusCreated, result)
}

// errTenantContextMissing (#678 R61): SAML ACS fail-closed sentinel.
var errTenantContextMissing = errors.New("missing or invalid tenant context")

// samlACSTenant (#678 R61): fail-closed tenant resolution for the SAML ACS
// path - uuid.Parse error or the zero UUID both reject (token-endpoint canon).
func samlACSTenant(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errTenantContextMissing
	}
	return id, nil
}

// handleConsentRevoke implements DELETE /api/v1/oauth/consent/{id} (extracted
// from the mux closure in R501 so the revoke path is directly unit-testable —
// consent_store_wiring_test family precedent).
func handleConsentRevoke(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool) {
	{
		parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
		if len(parts) < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "consent id required"}})
			return
		}
		consentID := parts[len(parts)-1]

		// SECURITY: authenticate and verify ownership BEFORE deleting --
		// previously the record was deleted before any identity check,
		// allowing cross-tenant consent deletion (R-cron P1-3 BOLA).
		userID := r.Header.Get("X-User-ID")
		tenantID := r.Header.Get("X-Tenant-ID")
		if userID == "" || tenantID == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "authentication required"}})
			return
		}

		// Delete the consent record from the store (ownership-checked).
		var consentRecScopes []string
		if mapRepoVar != nil {
			rec, gerr := mapRepoVar.Get(r.Context(), "oauth_consents", consentID)
			if gerr == nil && rec != nil {
				// Fail-closed: a record lacking tenant/user ownership fields
				// can never be deleted by anyone (prevents vacuous pass when
				// a future writer omits these fields).
				rtid, rtok := rec["tenant_id"].(string)
				ruid, ruok := rec["user_id"].(string)
				if !rtok || !ruok || rtid != tenantID || ruid != userID {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "consent not found"}})
					return
				}
				// (#775 R501) harvest the granted scopes so a full
				// withdrawal (no ?scope=) cascades over all of them.
				switch sv := rec["scopes"].(type) {
				case []string:
					consentRecScopes = sv
				case []any:
					for _, it := range sv {
						if str, ok := it.(string); ok && str != "" {
							consentRecScopes = append(consentRecScopes, str)
						}
					}
				case string:
					for _, str := range strings.Fields(sv) {
						if str != "" {
							consentRecScopes = append(consentRecScopes, str)
						}
					}
				}
			}
			// (#252 R101) the delete failure was only Warn'd before an
			// unconditional 200 {status:revoked} - users believed consent
			// was withdrawn while the record lived on.
			if err := mapRepoVar.Delete(r.Context(), "oauth_consents", consentID); err != nil {
				slog.Error("consent delete failed", "error", err, "consent_id", consentID)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "failed", "error": "consent record delete failed"})
				return
			}
		}

		scope := r.URL.Query().Get("scope")

		// Remembered consent: the map-repo collection above is NOT what
		// /oauth/authorize consults - that is the migration-owned
		// consent_records grant (consentStoreVar). Withdraw it here as well,
		// keyed by the path id (consent_records.id or client_id) and narrowed
		// by ?scope= exactly like the cascade, otherwise a "revoked" consent
		// would still skip the consent screen on the next authorize. A failure
		// is a 500: the grant still stands, so the caller must not be told
		// it was revoked. authorize only ever records grants for UUID users
		// and tenants, so a non-UUID identity cannot own one - logged, skipped.
		if consentStoreVar != nil {
			tid, terr := uuid.Parse(tenantID)
			uid, uerr := uuid.Parse(userID)
			if terr != nil || uerr != nil || tid == uuid.Nil || uid == uuid.Nil {
				slog.Warn("consent revoke: non-uuid identity, no consent_records grant can exist",
					"consent_id", consentID, "user_id", userID, "tenant_id", tenantID)
			} else {
				wctx := tenant.WithContext(r.Context(), &tenant.Context{TenantID: tid, IsolationLevel: tenant.IsolationShared})
				if err := consentStoreVar.Withdraw(wctx, tid, uid, consentID, scope); err != nil {
					slog.Error("consent_records withdrawal failed", "error", err, "consent_id", consentID, "user_id", userID, "scope", scope)
					writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "failed", "error": "consent record withdraw failed"})
					return
				}
			}
		}

		// (#775 R501) sa-108: with no ?scope= the cascade was skipped
		// entirely yet the response said {"status":"revoked"} - a full
		// consent withdrawal left every refresh token carrying the
		// withdrawn scopes alive indefinitely (the refresh flow never
		// re-checks consent records). The scope parameter now NARROWS the
		// cascade instead of gating it: absent scope -> withdraw every
		// scope recorded on the consent.
		var scopesToCascade []string
		if scope != "" {
			scopesToCascade = []string{scope}
		} else if consentRecScopes != nil {
			scopesToCascade = consentRecScopes
		}

		var cascadeResult map[string]any
		if pool != nil && userID != "" && len(scopesToCascade) > 0 {
			engine := consent.NewEngine(pool)
			var tok, sess int
			var cascadeErrs []error
			for _, sc := range scopesToCascade {
				result, err := engine.WithdrawCascade(r.Context(), userID, tenantID, sc)
				if err != nil {
					// (#252 R101 + #775 sa-110) aggregate EVERY scope's
					// failure and KEEP GOING: the consent record is already
					// deleted, so a fail-fast break left the remaining
					// scopes with no recovery path (the record can never be
					// re-read for a retry). Best-effort completion + one
					// honest failure response.
					cascadeErrs = append(cascadeErrs, fmt.Errorf("scope %s: %w", sc, err))
					continue
				}
				tok += result.AffectedTokens
				sess += result.AffectedSessions
			}
			if len(cascadeErrs) > 0 {
				slog.Error("consent cascade partially failed", "error", errors.Join(cascadeErrs...), "user_id", userID, "scopes", scopesToCascade, "affected_tokens", tok, "affected_sessions", sess)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "failed", "cascade": "partial", "affected_tokens": tok, "affected_sessions": sess, "error": "token/session revocation failed for some scopes; consent remains withdrawn but active sessions may persist"})
				return
			}
			cascadeResult = map[string]any{
				"status":            "revoked",
				"cascade":           "completed",
				"affected_tokens":   tok,
				"affected_sessions": sess,
			}
		} else if pool == nil {
			// Honest degraded shape: the record is withdrawn but no token
			// revocation ran (dev/fallback mode without a DB pool).
			cascadeResult = map[string]any{"status": "revoked", "cascade": "skipped_no_pool"}
		} else {
			// No scope could be derived (record missing or carried no
			// scopes): say so instead of pretending a cascade completed.
			cascadeResult = map[string]any{"status": "revoked", "cascade": "skipped_no_scope"}
		}
		writeJSON(w, http.StatusOK, cascadeResult)
	}
}
