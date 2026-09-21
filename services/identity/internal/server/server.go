// Package server wires up and runs the Identity Service gRPC server.
package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/services/identity/internal/conf"
	"github.com/ggid/ggid/services/identity/internal/data"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Server encapsulates the gRPC and HTTP servers for the Identity Service.
type Server struct {
	cfg     *conf.Config
	grpcSrv *grpc.Server
	httpSrv *http.Server
	idSvc   *service.IdentityService
}

// newGRPCServer creates a gRPC server with optional TLS based on GRPC_TLS_ENABLED env var.
// When TLS is explicitly enabled but cert/key is invalid, the server fails secure by default.
// Set GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK=true only in development environments to allow fallback.
// SECURITY (R25 P1): internal-auth unary interceptor (HMAC metadata) is
// enforced on every call regardless of TLS — plaintext with no secret is
// dev-only (LoadInternalSecrets returns dev secret in non-production).
func newGRPCServer() *grpc.Server {
	secret, prev := middleware.LoadInternalSecrets()
	secureOpts := middleware.SecureGRPCOptsWithPrev(secret, prev)
	if os.Getenv("GRPC_TLS_ENABLED") == "true" {
		certFile := os.Getenv("GRPC_TLS_CERT")
		keyFile := os.Getenv("GRPC_TLS_KEY")
		if certFile != "" && keyFile != "" {
			tlsCfg, err := tls.LoadX509KeyPair(certFile, keyFile)
			if err == nil {
				return grpc.NewServer(append(secureOpts, grpc.Creds(credentials.NewTLS(&tls.Config{
					Certificates: []tls.Certificate{tlsCfg},
					MinVersion:   tls.VersionTLS12,
				})))...)
			}
			if os.Getenv("GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK") != "true" {
				log.Fatalf("GRPC_TLS_ENABLED but cert/key invalid: %v; refusing to start with plaintext fallback. Set GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK=true only in dev.", err)
			}
			log.Printf("Warning: GRPC_TLS_ENABLED but cert/key invalid: %v, falling back to plaintext because GRPC_TLS_ALLOW_PLAINTEXT_FALLBACK=true", err)
		}
	}
	return grpc.NewServer(secureOpts...)
}

// New constructs a new Server with all dependencies wired up.
// httpServerTimeouts (#1013 R84) is the fleet-canon HTTP server timeout
// four-tuple (the org/policy shape from #507/#427): header deadline against
// slowloris, whole-body budget that accommodates legitimate slow SCIM bulk /
// CSV uploads, write budget for long bulk responses (identity has no SSE
// face, so the org/policy 60s fits), and a keepalive idle budget so pooled
// connections do not churn at the read deadline. Package-level so tests can
// pin the canon without constructing the DB-backed server.
var httpServerTimeouts = struct {
	ReadHeader, Read, Write, Idle time.Duration
}{
	ReadHeader: 10 * time.Second,
	Read:       30 * time.Second,
	Write:      60 * time.Second,
	Idle:       120 * time.Second,
}

// New creates a new identity Server (gRPC + HTTP).
func New(cfg *conf.Config) (*Server, error) {
	ctx := context.Background()

	// Create database connection pool.
	dbCfg := data.DBConfig{
		URL:             cfg.Database.URL,
		MaxConns:        cfg.Database.MaxConns,
		MinConns:        cfg.Database.MinConns,
		MaxConnLifetime: cfg.Database.MaxConnLifetime,
		MaxConnIdleTime: cfg.Database.MaxConnIdleTime,
	}
	pool, err := data.NewDB(ctx, dbCfg)
	if err != nil {
		return nil, fmt.Errorf("init database: %w", err)
	}

	repo := repository.NewPGRepository(pool)
	identitySvc := service.NewIdentityService(repo)

	grpcSrv := newGRPCServer()
	// Register gRPC handlers now that proto code is generated.
	identityGRPC := NewIdentityGRPCHandler(identitySvc)
	identityGRPC.RegisterGRPC(grpcSrv)

	httpHandler := NewHTTPHandler(identitySvc)

	// SCIM token management — DB-backed.
	scimRepo := newSCIMTokenRepo(pool)
	if err := scimRepo.EnsureSchema(ctx); err != nil {
		log.Printf("SCIM token schema ensure error (non-fatal): %v", err)
	}
	httpHandler.scimRepo = scimRepo

	// ReBAC tuple store.
	rebacRepo := newRelationTupleRepo(pool)
	if err := rebacRepo.EnsureSchema(ctx); err != nil {
		log.Printf("ReBAC schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetReBACRepo(rebacRepo)

	// JML lifecycle engine.
	jmlRepo := newLifecycleRepo(pool)
	if err := jmlRepo.EnsureSchema(ctx); err != nil {
		log.Printf("JML schema ensure error (non-fatal): %v", err)
	}
	httpHandler.lifecycleRepo = jmlRepo
	httpHandler.lifecycleEngine = newJMLEngine(jmlRepo)

	// Data governance compliance engine.
	dataRepo := newDataGovRepo(pool)
	if err := dataRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Data governance schema ensure error (non-fatal): %v", err)
	}
	httpHandler.dataGovRepo = dataRepo

	// ZTNA Access Broker.
	abRepo := newAccessBrokerRepo(pool)
	if err := abRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Access broker schema ensure error (non-fatal): %v", err)
	}
	httpHandler.abRepo = abRepo

	// Device posture + compliance.
	dpRepo := newDevicePostureRepo(pool, nil) // Redis wired later
	if err := dpRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Device posture schema ensure error (non-fatal): %v", err)
	}
	httpHandler.devicePostureRepo = dpRepo

	// Async import job system.
	importRepo := newImportJobRepo(pool)
	if err := importRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Import job schema ensure error (non-fatal): %v", err)
	}
	httpHandler.importJobRepo = importRepo

	// Privilege creep detection.
	pcRepo := newPrivilegeCreepRepo(pool)
	if err := pcRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Privilege creep schema ensure error (non-fatal): %v", err)
	}
	httpHandler.pcRepo = pcRepo

	// Privileged operations audit log.
	privilOpRepo := newPrivilegedOpRepo(pool)
	if err := privilOpRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Privileged ops schema ensure error (non-fatal): %v", err)
	}
	httpHandler.privilOpRepo = privilOpRepo

	// Automated access review scheduling.
	reviewSchedRepo := newReviewScheduleRepo(pool)
	if err := reviewSchedRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Review schedule schema ensure error (non-fatal): %v", err)
	}
	httpHandler.reviewSchedRepo = reviewSchedRepo

	// NHI PG repos (replaces in-memory maps).
	nhiPGRepo := newNHIPGRepo(pool)
	if err := nhiPGRepo.EnsureSchema(ctx); err != nil {
		log.Printf("NHI identity schema ensure error (non-fatal): %v", err)
	}
	nhiRiskPGRepo := newNHIRiskPGRepo(pool)
	if err := nhiRiskPGRepo.EnsureSchema(ctx); err != nil {
		log.Printf("NHI risk schema ensure error (non-fatal): %v", err)
	}

	// Wire NHI PG repos to handler fields.
	httpHandler.nhiPGRepo = nhiPGRepo
	httpHandler.nhiRiskPGRepo = nhiRiskPGRepo

	// Journey definitions (JDL).
	journeyRepo := newJourneyRepo(pool)
	if err := journeyRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Journey schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetJourneyRepo(journeyRepo)

	// Federation Hub.
	fedRepo := newFederationRepo(pool)
	if err := fedRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Federation schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetFedRepo(fedRepo)

	// JIT user provisioning.
	jitRepo := newJITRepo(pool)
	if err := jitRepo.EnsureSchema(ctx); err != nil {
		log.Printf("JIT schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetJITRepo(jitRepo)

	// Per-tenant rate limiting.
	rlRepo := newRateLimitRepo(pool, nil)
	if err := rlRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Rate limit schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetRateLimitRepo(rlRepo)

	// DLP (Data Loss Prevention).
	dlpRepo := newDLPRepo(pool)
	if err := dlpRepo.EnsureSchema(ctx); err != nil {
		log.Printf("DLP schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetDLPRepo(dlpRepo)

	// Secret Broker (Zero-Trust Secret Brokering).
	sbRepo := newSecretBrokerRepo(pool)
	if err := sbRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Secret broker schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetSecretBrokerRepo(sbRepo)

	// Consent Management (GDPR Art. 7 & 17).
	consentRepo := newConsentRepo(pool)
	if err := consentRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Consent schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetConsentRepo(consentRepo)

	// Provisioning webhooks (#53 batch-3 part-2): webhook_endpoints table.
	webhookRepo := newProvisioningWebhookRepo(pool)
	if err := webhookRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Provisioning webhook schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetProvisioningWebhookRepo(webhookRepo)

	// HR Connector Framework.
	hrRepo := newHRConnectorRepo(pool)
	if err := hrRepo.EnsureSchema(ctx); err != nil {
		log.Printf("HR connector schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetHRConnectorRepo(hrRepo)

	// Dormant account detection + ghost reconciliation.
	dRepo := newDormantRepo(pool)
	if err := dRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Dormant schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetDormantRepo(dRepo)

	// RLS Administration.
	rlsRepo := newRLSRepo(pool)
	httpHandler.SetRLSRepo(rlsRepo)

	// Tenant Quota Engine.
	qRepo := newQuotaRepo(pool)
	if err := qRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Quota schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetQuotaRepo(qRepo)
	// (#270 R110) the service-level claimer covers ALL create paths (REST,
	// SCIM single/bulk, CSV import) - the handler-only claim covered 1 of 4.
	identitySvc.SetQuotaClaimer(qRepo)

	// Secrets Management (Vault/KMS/env).
	sRepo := newSecretRepo(pool)
	if err := sRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Secrets schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetSecretRepo(sRepo)

	// Automated Backup System.
	bRepo := newBackupRepo(pool)
	if err := bRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Backup schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetBackupRepo(bRepo)

	// Policy memory map repo (lifecycle_rules + review_campaigns).
	ipmRepo := newIdentityPolicyMapRepo(pool)
	if err := ipmRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Identity policy map schema ensure error (non-fatal): %v", err)
	}
	httpHandler.SetIdentityPolicyMapRepo(ipmRepo)

	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	// (#233 R93 tranche 5 / #R99 F2) InternalAuthPathOnly gates only
	// /internal/ paths, and identity registers none - a permanent no-op.
	// Every authorization decision in this service trusts gateway-injected
	// headers (X-Scopes/X-User-ID/X-Tenant-ID), so direct port access with
	// forged headers bypassed ALL admin gates. Require the gateway relay
	// signature like auth/audit/org/policy (#233); whitelist only the
	// health/metrics probes and the public tenants/resolve endpoint.
	internalMW := middleware.RelayAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
		Whitelist:  identityRelayWhitelist,
	})(middleware.InternalAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
	})(identityStripClientHeaders(httpHandler)))

	httpSrv := &http.Server{
		Addr:           cfg.HTTP.Addr,
		MaxHeaderBytes: 1 << 20, // 1MB max headers
		// (#611 R37) fleet canon: recovery outermost (see org main.go:179).
		// (#825 R49) RequestID + SecurityHeaders join (oauth canon): direct
		// requests get a correlation key and the direct face carries
		// HSTS/X-Frame-Options/CSP.
		Handler: middleware.RequestID(middleware.PanicRecovery(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			internalMW.ServeHTTP(w, r)
		})))),
		// (#1013 R84) fleet canon (#507/#427): identity was the last holdout -
		// ReadTimeout 10s covered the WHOLE body (slow legitimate SCIM bulk /
		// 10MB CSV uploads got cut mid-body on WAN links), headers had no
		// deadline (slowloris), and idle keepalives churned at the 10s read
		// budget. Same four-tuple as org/policy: identity has no SSE face.
		ReadHeaderTimeout: httpServerTimeouts.ReadHeader,
		ReadTimeout:       httpServerTimeouts.Read,
		WriteTimeout:      httpServerTimeouts.Write,
		IdleTimeout:       httpServerTimeouts.Idle,
	}

	return &Server{
		cfg:     cfg,
		grpcSrv: grpcSrv,
		httpSrv: httpSrv,
		idSvc:   identitySvc,
	}, nil
}

// Run starts the gRPC and HTTP servers and blocks until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	// gRPC listener
	lis, err := net.Listen("tcp", s.cfg.GRPC.Addr)
	if err != nil {
		return fmt.Errorf("listen grpc: %w", err)
	}

	errCh := make(chan error, 2)

	go func() {
		log.Printf("Identity gRPC server listening on %s", s.cfg.GRPC.Addr)
		if err := s.grpcSrv.Serve(lis); err != nil {
			errCh <- fmt.Errorf("grpc serve: %w", err)
		}
	}()

	go func() {
		log.Printf("Identity HTTP server listening on %s", s.cfg.HTTP.Addr)
		if err := s.httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("http serve: %w", err)
		}
	}()

	select {
	case <-ctx.Done():
		log.Printf("Identity server shutting down...")
		// (#464 R258) GracefulStop is unbounded - a hung long-lived RPC
		// would starve the HTTP 10s shutdown below entirely. oauth's
		// bounded pattern (5s -> Stop) adopted; R337 notes identity gRPC
		// currently has ~0 consumers, so this is defense for when one lands.
		if s.grpcSrv != nil {
			grpcDone := make(chan struct{})
			go func() { s.grpcSrv.GracefulStop(); close(grpcDone) }()
			select {
			case <-grpcDone:
			case <-time.After(5 * time.Second):
				s.grpcSrv.Stop()
			}
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

// identityRelayWhitelist lists the paths served WITHOUT the gateway relay
// signature: health/metrics probes plus the public tenants/resolve
// endpoint. Everything else (all /api/v1/* authorization surfaces trusting
// X-Scopes/X-User-ID/X-Tenant-ID) MUST stay relay-gated - regression-tested
// in r233_identity_relay_wiring_test.go.
var identityRelayWhitelist = []string{"/healthz", "/health", "/metrics", "/readyz", "/api/v1/tenants/resolve"}

// identityStripClientHeaders (#706 R71) mirrors oauth's #563 R321 canon:
// whitelisted paths skip the relay gate, so client-supplied identity headers
// would pass through unstripped on entries that bypass the gateway (direct
// :9002, second LB, route drift). No current whitelisted face consumes them
// (tenants/resolve is GET+slug only), but any future addition must not
// inherit header-as-identity semantics by default.
// (#888 R29) matching goes through middleware.WhitelistMatch - the SAME
// exact/prefix rule the relay gate uses. The old bare strings.HasPrefix
// over-stripped: whitelist entry "/api/v1/tenants/resolve" would also strip
// headers on a future relay-gated "/api/v1/tenants/resolve-stats", silently
// fail-closing that route.
func identityStripClientHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range identityRelayWhitelist {
			if middleware.WhitelistMatch(r.URL.Path, p) {
				r.Header.Del("X-User-ID")
				r.Header.Del("X-User-Email")
				r.Header.Del("X-User-Roles")
				r.Header.Del("X-Tenant-ID")
				r.Header.Del("X-Role")
				r.Header.Del("X-Scopes")
				break
			}
		}
		next.ServeHTTP(w, r)
	})
}
