// Package main is the entry point for the Policy Engine service.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	pb "github.com/ggid/ggid/api/gen/policy/v1"
	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/services/policy/internal/config"
	"github.com/ggid/ggid/services/policy/internal/data"
	"github.com/ggid/ggid/services/policy/internal/handler"
	"github.com/ggid/ggid/services/policy/internal/repository"
	httpserver "github.com/ggid/ggid/services/policy/internal/server"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// newGRPCServer creates a gRPC server with optional TLS based on GRPC_TLS_ENABLED env var.
func newGRPCServer() *grpc.Server {
	mwSecret, _ := middleware.LoadInternalSecrets()
	if os.Getenv("GRPC_TLS_ENABLED") == "true" {
		certFile := os.Getenv("GRPC_TLS_CERT")
		keyFile := os.Getenv("GRPC_TLS_KEY")
		if certFile != "" && keyFile != "" {
			tlsCfg, err := tls.LoadX509KeyPair(certFile, keyFile)
			if err == nil {
				return grpc.NewServer(append(middleware.SecureGRPCOpts(mwSecret), grpc.Creds(credentials.NewTLS(&tls.Config{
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
	return grpc.NewServer(middleware.SecureGRPCOpts(mwSecret)...)
}

func main() {
	migrateOnly := flag.Bool("migrate-only", false, "Run database migrations and exit")
	flag.Parse()

	cfg := config.FromEnv()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Connect to PostgreSQL
	db, err := data.New(ctx, cfg.DB)
	if err != nil {
		log.Fatalf("failed to connect database: %v", err)
	}
	defer db.Close()
	log.Println("Policy Engine: database connected")

	// Initialize repositories
	roleRepo := repository.NewRoleRepository(db)
	permRepo := repository.NewPermissionRepository(db)
	policyRepo := repository.NewPolicyRepository(db)
	userRoleRepo := repository.NewUserRoleRepository(db)

	// Initialize services
	roleSvc := service.NewRoleService(roleRepo, permRepo, userRoleRepo)
	policySvc := service.NewPolicyService(policyRepo)
	evaluator := service.NewEvaluator(roleRepo, userRoleRepo, policyRepo)

	if *migrateOnly {
		log.Println("Policy Engine: migration mode, skipping server start")
		return
	}

	// Initialize NATS audit publisher (best-effort — service runs without NATS)
	var auditor *audit.Publisher
	if pub, err := audit.NewPublisher(ctx, cfg.NATSURL); err != nil {
		log.Printf("Policy Engine: NATS unavailable, audit events disabled: %v", err)
	} else {
		auditor = pub
		defer auditor.Close()
		log.Println("Policy Engine: NATS audit publisher connected")
	}

	// Initialize gRPC handlers
	roleHandler := handler.NewRoleHandler(roleSvc, auditor)
	permHandler := handler.NewPermissionHandler(roleSvc)
	policyHandler := handler.NewPolicyHandler(policySvc, evaluator)

	// Start gRPC server
	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", cfg.GRPCAddr, err)
	}
	grpcServer := newGRPCServer()
	pb.RegisterRoleServiceServer(grpcServer, roleHandler)
	pb.RegisterPermissionServiceServer(grpcServer, permHandler)
	pb.RegisterPolicyServiceServer(grpcServer, policyHandler)

	go func() {
		log.Printf("Policy Engine: gRPC listening on %s", cfg.GRPCAddr)
		if err := grpcServer.Serve(lis); err != nil {
			log.Fatalf("gRPC serve: %v", err)
		}
	}()

	// Start HTTP server (health + REST API for Console)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		// (#361 R171) static "ready" lied as readiness while the process
		// held a DB pool that could be dead. Mirror audit's /readyz: ping
		// with a short timeout, 503 when unreachable.
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("database unreachable"))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ready"))
	})
	// REST API endpoints
	httpAPI := httpserver.NewHTTPServer(roleSvc, policySvc, evaluator)
	httpAPI.SetPool(db) // Enable DB-backed queries (RBAC route permissions, blast radius, etc.)
	// Wire DB-backed campaign store for SOX-compliant access review persistence.
	httpAPI.SetCampaignRepo(httpserver.NewCampaignRepo(db))
	// Wire JIT request repository for PAM zero-standing privileges.
	jitRepo := repository.NewJITRequestRepository(db)
	if err := jitRepo.EnsureSchema(ctx); err != nil {
		log.Printf("JIT schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetJITRepo(jitRepo)

	// Start background JIT expiry cleanup (P1-5: expired roles must be revoked).
	go httpserver.StartJITExpiryJanitor(httpAPI, ctx)

	// Policy memory map repo (conditional_access, access_requests, optimization, auto_assign).
	pmRepo := httpserver.NewPolicyMapRepo(db)
	if err := pmRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Policy map schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetPolicyMapRepo(pmRepo)

	// Unified PDP (Policy Decision Point).
	pdpRepo := httpserver.NewPDPRepo(db)
	if err := pdpRepo.EnsureSchema(ctx); err != nil {
		log.Printf("PDP schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetPDPRepo(pdpRepo)

	// Unified Risk Engine.
	riskRepo := httpserver.NewRiskRepo(db)
	if err := riskRepo.EnsureSchema(ctx); err != nil {
		log.Printf("Risk schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetRiskRepo(riskRepo)

	// SoD rules + violations PG repo.
	sodRepo := httpserver.NewSodPGRepo(db)
	if err := sodRepo.EnsureSchema(ctx); err != nil {
		log.Printf("SoD schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetSodRepo(sodRepo)

	httpAPI.RegisterRoutes(mux)

	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	// (#233 R93) NON-/internal/ admin surfaces previously had zero
	// in-service authz: InternalAuthPathOnly only gates /internal/, so any
	// in-cluster caller could dial the HTTP port directly with forged
	// X-Scopes/X-User-ID/X-Tenant-ID headers (delegation minting trusted
	// them raw). RelayAuthPathOnly requires the reserved gateway-relay
	// signature on every non-internal path - only the gateway (which has
	// JWT-verified the caller and re-derived the identity headers) can
	// produce it. /internal/ keeps its service-identity InternalAuth gate.
	relayMux := middleware.RelayAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
		Whitelist:  []string{"/healthz", "/health", "/metrics", "/readyz"},
	})(middleware.InternalAuthPathOnly(middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
	})(mux))

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		MaxHeaderBytes:    1 << 20,          // 1MB max headers
		ReadHeaderTimeout: 10 * time.Second, // (#427 R220) slowloris: header read deadline
		ReadTimeout:       30 * time.Second, // (#507 R294) no request timeouts: a slow body or hung handler hung the conn forever
		WriteTimeout:      60 * time.Second, // (#507 R294) org/policy have no streaming routes
		IdleTimeout:       120 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			defer func() {
				if rvr := recover(); rvr != nil {
					// (#144 R58 sa-149 follow-up) same shape as
					// pkg/middleware.PanicRecovery: JSON envelope with
					// application/json and slog correlation instead of
					// text/plain http.Error + bare log.Printf.
					slog.Error("panic recovered in policy handler",
						"panic", rvr,
						"request_id", r.Header.Get("X-Request-ID"),
						"method", r.Method,
						"path", r.URL.Path,
						"stack", string(debug.Stack()))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"internal server error"}`))
				}
			}()
			relayMux.ServeHTTP(w, r)
		}),
	}

	go func() {
		log.Printf("Policy Engine: HTTP listening on %s", cfg.HTTPAddr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Wait for shutdown signal
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	// Set shutdown flag so health checks return 503.
	shutdown.New(&shutdown.Resources{HTTPServer: httpServer}).Execute()

	log.Println("Policy Engine: shutting down...")
	// (#464 R259) bounded GracefulStop (oauth pattern; see audit cmd).
	{
		done := make(chan struct{})
		go func() { grpcServer.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			grpcServer.Stop()
		}
	}
	// HTTP already shut down by execute() above
	log.Println("Policy Engine: stopped")
}
