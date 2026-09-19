// Package main is the entry point for the Org Service.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	pb "github.com/ggid/ggid/api/gen/org/v1"
	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/services/org/internal/config"
	"github.com/ggid/ggid/services/org/internal/data"
	"github.com/ggid/ggid/services/org/internal/handler"
	"github.com/ggid/ggid/services/org/internal/repository"
	httpserver "github.com/ggid/ggid/services/org/internal/server"
	"github.com/ggid/ggid/services/org/internal/service"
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
	migrateOnly := flag.Bool("migrate-only", false, "Run migrations only and exit")
	flag.Parse()

	cfg := config.FromEnv()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	db, err := data.New(ctx, cfg.DB)
	if err != nil {
		log.Fatalf("failed to connect database: %v", err)
	}
	defer db.Close()
	log.Println("Org Service: database connected")

	// Initialize repositories
	tenantRepo := repository.NewTenantRepository(db)
	orgRepo := repository.NewOrgRepository(db)
	deptRepo := repository.NewDeptRepository(db)
	teamRepo := repository.NewTeamRepository(db)
	memberRepo := repository.NewMembershipRepository(db)

	// Initialize services
	tenantSvc := service.NewTenantService(tenantRepo)
	orgSvc := service.NewOrgService(orgRepo)
	deptSvc := service.NewDeptService(deptRepo)
	teamSvc := service.NewTeamService(teamRepo)
	memberSvc := service.NewMembershipService(memberRepo)

	if *migrateOnly {
		log.Println("Org Service: migration mode, skipping server start")
		return
	}

	// Initialize gRPC handlers
	// Initialize NATS audit publisher (best-effort — service runs without NATS)
	var auditor *audit.Publisher
	if pub, err := audit.NewPublisher(ctx, cfg.NATSURL); err != nil {
		log.Printf("Org Service: NATS unavailable, audit events disabled: %v", err)
	} else {
		auditor = pub
		defer auditor.Close()
		log.Println("Org Service: NATS audit publisher connected")
	}

	tenantHandler := handler.NewTenantHandler(tenantSvc, auditor)
	orgHandler := handler.NewOrgHandler(orgSvc)
	deptHandler := handler.NewDeptHandler(deptSvc, orgSvc)
	teamHandler := handler.NewTeamHandler(teamSvc, orgSvc)
	memberHandler := handler.NewMembershipHandler(memberSvc, auditor)

	// Start gRPC server
	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", cfg.GRPCAddr, err)
	}
	grpcServer := newGRPCServer()
	pb.RegisterTenantServiceServer(grpcServer, tenantHandler)
	pb.RegisterOrganizationServiceServer(grpcServer, orgHandler)
	pb.RegisterDepartmentServiceServer(grpcServer, deptHandler)
	pb.RegisterTeamServiceServer(grpcServer, teamHandler)
	pb.RegisterMembershipServiceServer(grpcServer, memberHandler)

	go func() {
		log.Printf("Org Service: gRPC listening on %s", cfg.GRPCAddr)
		if err := grpcServer.Serve(lis); err != nil {
			log.Fatalf("gRPC serve: %v", err)
		}
	}()

	// HTTP server (health + REST API for Console)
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
	httpAPI := httpserver.NewHTTPServer(orgSvc, deptSvc, teamSvc, memberSvc, tenantSvc, cfg.NATSURL)
	// (#578 R27) org role bindings leave the process-local sync.Map for a
	// real table (migration 069); unwired store fails writes with 503.
	rbStore := httpserver.NewOrgRoleBindingPGStore(db)
	if err := rbStore.EnsureSchema(context.Background()); err != nil {
		log.Printf("Org role binding schema ensure error (non-fatal): %v", err)
	}
	httpAPI.SetRoleBindingStore(rbStore)
	httpAPI.RegisterRoutes(mux)

	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	// (#233 R93 tranche 2) non-/internal/ admin surfaces require the
	// reserved gateway-relay signature (only the gateway can produce it);
	// /internal/ keeps the service-identity InternalAuth gate.
	protectedMux := middleware.RelayAuthPathOnly(middleware.InternalAuthConfig{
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
		// (#507 R295) inline recover removed - the pkg/middleware version
		// carries the headersSent guard (panic-after-flush: log only,
		// never append the 500 envelope into a partial body).
		// (#825 R47) RequestID joins PanicRecovery (auth/identity/oauth
		// canon): direct-connect (#410-family) requests previously had no
		// request_id, so error envelopes and logs had no correlation key.
		// (#825 R49) SecurityHeaders joins (oauth canon): direct face
		// carries HSTS/X-Frame-Options/CSP.
		Handler: middleware.PanicRecovery(middleware.RequestID(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			protectedMux.ServeHTTP(w, r)
		})))),
	}

	go func() {
		log.Printf("Org Service: HTTP listening on %s", cfg.HTTPAddr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	// Set shutdown flag so health checks return 503.
	shutdown.New(&shutdown.Resources{HTTPServer: httpServer}).Execute()

	log.Println("Org Service: shutting down...")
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
	log.Println("Org Service: stopped")
}
