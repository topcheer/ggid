// Package main is the entry point for the Audit Service.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	pb "github.com/ggid/ggid/api/gen/audit/v1"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/services/audit/internal/alerting"
	"github.com/ggid/ggid/services/audit/internal/config"
	"github.com/ggid/ggid/services/audit/internal/consumer"
	"github.com/ggid/ggid/services/audit/internal/data"
	"github.com/ggid/ggid/services/audit/internal/detection"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/handler"
	"github.com/ggid/ggid/services/audit/internal/repository"
	httpserver "github.com/ggid/ggid/services/audit/internal/server"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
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
	noConsumer := flag.Bool("no-consumer", false, "Disable NATS consumer (query-only mode)")
	flag.Parse()

	cfg := config.FromEnv()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	db, err := data.New(ctx, cfg.DB)
	if err != nil {
		cancel()
		log.Fatalf("failed to connect database: %v", err)
	}
	defer db.Close()
	log.Println("Audit Service: database connected")

	// Initialize hash chain for tamper-evident audit events.
	// In production (GGID_ENV != "test" and != "dev"), a missing secret is fatal —
	// audit events without hash chain have no legal/compliance integrity guarantee.
	if cfg.HashChainSecret != "" {
		domain.SetHashChainSecret([]byte(cfg.HashChainSecret))
		log.Println("Audit Service: hash chain enabled")
	} else {
		env := os.Getenv("GGID_ENV")
		if env == "test" || env == "dev" {
			log.Println("Audit Service: WARNING — AUDIT_HASH_CHAIN_SECRET not set, hash chain disabled (acceptable in test/dev)")
		} else {
			log.Fatalf("Audit Service: FATAL — AUDIT_HASH_CHAIN_SECRET not set in production. Audit events cannot be tamper-evident. Set AUDIT_HASH_CHAIN_SECRET or GGID_ENV=test/dev to override.")
		}
	}

	// Initialize repository and service
	repo := repository.NewAuditRepository(db)
	auditSvc := service.NewAuditService(repo)
	var detEngine *detection.Engine // function-scoped for alert callback

	if *migrateOnly {
		log.Println("Audit Service: migration mode, skipping server start")
		return
	}

	// Who is told when something has to be looked at: the webhook the alert
	// engine uses too. There is none unless ALERT_WEBHOOK_URL is set.
	var notifier alerting.Notifier
	if webhookURL := os.Getenv("ALERT_WEBHOOK_URL"); webhookURL != "" {
		notifier = alerting.NewWebhookNotifier(webhookURL, os.Getenv("ALERT_WEBHOOK_SECRET"))
	}

	// Start NATS consumer (unless disabled)
	var natsConsumer *consumer.EventConsumer
	if !*noConsumer {
		nc, err := consumer.New(ctx, cfg.NATS, repo)
		if err != nil {
			log.Fatalf("failed to create NATS consumer: %v", err)
		}

		// Wire ITDR detection engine into the consumer loop.
		if db != nil {
			engineRepo := repository.NewITDRRepository(db)

			// Use Redis StateStore for multi-replica safety. Fall back to MemStateStore if Redis unavailable.
			var stateStore detection.StateStore
			if redisURL := os.Getenv("REDIS_URL"); redisURL != "" {
				opts, err := redis.ParseURL(redisURL)
				if err == nil {
					rdb := redis.NewClient(opts)
					stateStore = detection.NewRedisStateStore(rdb)
					log.Println("Audit Service: ITDR using Redis StateStore (multi-replica safe)")
				}
			}
			if stateStore == nil {
				stateStore = detection.NewMemStateStore()
				log.Println("Audit Service: ITDR using MemStateStore (single-replica only)")
			}

			detEngine = detection.NewEngine(engineRepo, stateStore)
			detection.RegisterKB192Rules(detEngine.Registry())
			nc.SetEngine(detEngine)
			log.Println("Audit Service: ITDR detection engine enabled")
		}

		// An event that no delivery can store is kept, not dropped.
		if db != nil {
			kept := repository.NewDeadLetterRepository(db)
			if err := kept.EnsureSchema(ctx); err != nil {
				// Not fatal: such an event is then left unacknowledged, and
				// /readyz reports it as not kept.
				log.Printf("Warning: DeadLetter EnsureSchema failed: %v", err)
			} else {
				nc.SetDeadLetterStore(kept)
				log.Println("Audit Service: events that cannot be stored are kept in audit_dead_letters")
			}
		}
		nc.SetNotifier(notifier)

		if err := nc.Start(); err != nil {
			log.Fatalf("failed to start NATS consumer: %v", err)
		}
		natsConsumer = nc
		log.Println("Audit Service: NATS consumer started")
	}

	// Initialize gRPC handler
	auditHandler := handler.NewAuditHandler(auditSvc)

	// Start gRPC server (TLS-aware via GRPC_TLS_ENABLED env var)
	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", cfg.GRPCAddr, err)
	}
	grpcServer := newGRPCServer()
	pb.RegisterAuditServiceServer(grpcServer, auditHandler)

	go func() {
		log.Printf("Audit Service: gRPC listening on %s", cfg.GRPCAddr)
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
		// (#806 R40) db==nil is a legitimate assembly (ITDR-optional mode),
		// but the probe used to report a bare 200 "ok" - indistinguishable
		// from a fully-wired instance. org/policy are strict fail-closed
		// (#361 R171); audit keeps serving in degraded mode but now SAYS so,
		// so orchestrators and operators can tell the two readinesses apart.
		if db == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"degraded","db":"not_configured"}`))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("not ready"))
			return
		}
		if natsConsumer != nil {
			// Ready, and saying what became of the events: the query API is
			// up whether or not they are being stored.
			body, err := json.Marshal(map[string]any{"status": "ready", "ingest": natsConsumer.IngestStatus(r.Context())})
			if err == nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write(body)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ready"))
	})
	// REST API endpoints
	httpAPI := httpserver.NewHTTPServer(auditSvc)
	if db != nil {
		httpAPI.SetPool(db)
	}

	// Wire ITDR repository into HTTP server for API queries.
	if db != nil {
		itdrRepo := repository.NewITDRRepository(db)
		// Ensure tables exist at startup.
		if err := itdrRepo.EnsureSchema(ctx); err != nil {
			log.Printf("Warning: ITDR EnsureSchema failed: %v", err)
		}
		httpAPI.SetITDRRepository(itdrRepo)

		// Memory map batch 2: integrity, webhook_deliveries, dsr_requests, collect_schedules, dedup
		mmRepo2 := httpserver.NewAuditMemoryMapRepo2(db)
		if err := mmRepo2.EnsureSchema(ctx); err != nil {
			log.Printf("Warning: MemoryMap2 EnsureSchema failed: %v", err)
		}
		httpAPI.SetMemMapRepo2(mmRepo2)

		// Composite detection rules (Task-C): PG-backed persistence replacing
		// the in-memory map so rules survive restarts and stay consistent
		// across replicas.
		compositeRepo := httpserver.NewCompositeRuleRepo(db)
		if err := compositeRepo.EnsureSchema(ctx); err != nil {
			log.Printf("Warning: CompositeRule EnsureSchema failed: %v", err)
		}
		httpAPI.SetCompositeRepo(compositeRepo)

		// Threat Intelligence Integration Hub (B-37).
		threatRepo := repository.NewThreatIntelRepository(db)
		if err := threatRepo.EnsureSchema(ctx); err != nil {
			log.Printf("Warning: ThreatIntel EnsureSchema failed: %v", err)
		}
		httpAPI.SetThreatIntelRepo(threatRepo)

		// CCM (Continuous Compliance Monitoring) repository (KB-280).
		ccmRepo := repository.NewCCMRepository(db)
		if err := ccmRepo.EnsureSchema(ctx); err != nil {
			log.Printf("Warning: CCM EnsureSchema failed: %v", err)
		}
		httpAPI.SetCCMRepository(ccmRepo)
		httpAPI.SetCCMPool(db) // KB-346: enable real DB queries in CCM engine

		// Start async collector goroutine.
		collector := httpserver.NewIntelCollector(threatRepo)
		go collector.Run(ctx, 10*time.Minute)

		log.Println("Audit Service: ITDR + Threat Intel API enabled")
	}

	httpAPI.RegisterRoutes(mux)

	// Start periodic audit retention cleanup (90-day default, hourly check).
	if db != nil {
		go httpAPI.StartRetentionCleanup(ctx, time.Hour)
		log.Println("audit retention cleanup goroutine started (1h interval, 90-day retention)")
	}

	mwSecret, mwPrevSecret := middleware.LoadInternalSecrets()
	icfg := middleware.InternalAuthConfig{
		Secret:     mwSecret,
		PrevSecret: mwPrevSecret,
	}
	// (#233 R93 tranche 3) non-/internal/ admin surfaces require the
	// reserved gateway-relay signature. /api/v1/audit/usage stays under its
	// own InternalAuthPaths gate (gateway-metering signs it with a service
	// identity, not the relay identity) so it is whitelisted here and gated
	// by the inner layer.
	protectedMux := middleware.RelayAuthPathOnly(middlewareInternalAuthConfigWhitelisted(icfg))(middleware.InternalAuthPaths(icfg,
		"/api/v1/audit/usage", // (#142 R58) ingest+query write billing data and are reachable on the service port
	)(middleware.InternalAuthPathOnly(icfg)(mux)))

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		MaxHeaderBytes:    1 << 20,          // 1MB max headers
		ReadHeaderTimeout: 10 * time.Second, // (#427 R220) slowloris: header read deadline
		ReadTimeout:       30 * time.Second, // (#507 R294) no request timeouts: hung handlers hung the conn forever
		WriteTimeout:      10 * time.Minute, // (#507 R294) generous bound: audit has SSE (/api/v1/audit/stream) - a short WriteTimeout would kill live streams; EventSource clients auto-reconnect when this fires
		IdleTimeout:       120 * time.Second,
		// (#507 R295) inline recover removed - the pkg/middleware version
		// carries the headersSent guard (panic-after-flush: log only,
		// never append the 500 envelope into a partial body).
		// (#825 R47) RequestID joins PanicRecovery (auth/identity/oauth
		// canon): direct-connect (#410-family) requests previously had no
		// request_id, so error envelopes and logs had no correlation key.
		// (#825 R49) SecurityHeaders joins (oauth canon): direct face
		// carries HSTS/X-Frame-Options/CSP.
		Handler: middleware.RequestID(middleware.PanicRecovery(middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB max body
			protectedMux.ServeHTTP(w, r)
		})))),
	}

	// SIEM Forwarder — forward audit events to external SIEM (Splunk/Datadog/Elasticsearch)
	var siemForwarder *audit.SIEMForwarder
	if siemEndpoint := os.Getenv("SIEM_ENDPOINT"); siemEndpoint != "" {
		siemProvider := audit.SIEMProvider(os.Getenv("SIEM_PROVIDER"))
		if siemProvider == "" {
			siemProvider = audit.SIEMProviderGeneric
		}
		siemCfg := audit.DefaultSIEMConfig()
		siemCfg.Provider = siemProvider
		siemCfg.Endpoint = siemEndpoint
		siemCfg.APIKey = os.Getenv("SIEM_API_KEY")
		siemCfg.IndexName = os.Getenv("SIEM_INDEX")
		siemForwarder = audit.NewSIEMForwarder(siemCfg)
		// Wire custom CA cert for SIEM TLS if provided
		if caCertPath := os.Getenv("SIEM_CA_CERT"); caCertPath != "" {
			if pemData, err := os.ReadFile(caCertPath); err == nil {
				caPool := x509.NewCertPool()
				if caPool.AppendCertsFromPEM(pemData) {
					siemForwarder.SetCAPool(caPool)
					log.Printf("SIEM: custom CA cert loaded from %s", caCertPath)
				}
			}
		}
		siemForwarder.Start(ctx)
		log.Printf("Audit Service: SIEM forwarder started (provider=%s, endpoint=%s)", siemProvider, siemEndpoint)
	}

	// Alert Engine — real-time alerting on audit events.
	// Rules loaded from ALERT_RULES_CONFIG (JSON file) + alert_rules table (DB).
	var alertEngine *alerting.AlertEngine
	var alertNc *nats.Conn

	// Load rules from DB first (if available).
	var allRules []*alerting.AlertRule
	if db != nil {
		dbRules, err := alerting.LoadAlertRulesFromDB(ctx, db)
		if err != nil {
			log.Printf("Audit Service: failed to load alert rules from DB: %v", err)
		} else if len(dbRules) > 0 {
			allRules = append(allRules, dbRules...)
			log.Printf("Audit Service: loaded %d alert rules from DB", len(dbRules))
		}
	}

	// Merge file-based rules.
	if alertConfigPath := os.Getenv("ALERT_RULES_CONFIG"); alertConfigPath != "" {
		rulesData, err := os.ReadFile(alertConfigPath)
		if err != nil {
			log.Printf("Audit Service: failed to read alert rules config: %v", err)
		} else {
			var rules []*alerting.AlertRule
			if err := json.Unmarshal(rulesData, &rules); err != nil {
				log.Printf("Audit Service: failed to parse alert rules config: %v", err)
			} else {
				allRules = append(allRules, rules...)
				log.Printf("Audit Service: loaded %d alert rules from file", len(rules))
				alertEngine = alerting.NewAlertEngine(notifier)
				for _, rule := range allRules {
					// (#885 R75) reject misconfigured rules at the load
					// boundary: threshold<=0 fired on EVERY matching event
					// and window<=0 stormed or silenced the rule.
					if err := alerting.ValidateAlertRule(rule); err != nil {
						log.Printf("Audit Service: skipping invalid alert rule: %v", err)
						continue
					}
					alertEngine.AddRule(rule)
				}

				// Subscribe to NATS audit events for real-time evaluation.
				alertNc, err = nats.Connect(cfg.NATS.URL,
					nats.MaxReconnects(-1),
					nats.ReconnectWait(2*time.Second),
				)
				if err != nil {
					log.Printf("Audit Service: failed to connect NATS for alerting: %v", err)
				} else {
					subject := cfg.NATS.Subject
					_, err = alertNc.Subscribe(subject, func(m *nats.Msg) {
						var event domain.AuditEvent
						if err := json.Unmarshal(m.Data, &event); err != nil {
							return
						}
						userID := ""
						if event.ActorID != nil {
							userID = event.ActorID.String()
						}
						alertEngine.Evaluate(ctx, &alerting.AlertEvent{
							TenantID:  event.TenantID.String(),
							Action:    event.Action,
							UserID:    userID,
							IPAddress: event.IPAddress,
							Timestamp: event.CreatedAt,
							Fields:    event.Metadata,
						})
					})
					if err != nil {
						log.Printf("Audit Service: failed to subscribe for alerting: %v", err)
					} else {
						log.Printf("Audit Service: alert engine started (%d rules loaded (DB+file), subject=%s)", len(rules), subject)
					}
				}
			}
		}
	}

	// Wire ITDR detection → alert engine: when the detection engine fires,
	// forward critical detections as alert events for notification.
	if detEngine != nil && alertEngine != nil {
		detEngine.SetCallback(func(ctx context.Context, det *domain.Detection) {
			sev := string(det.Severity)
			if sev == "critical" || sev == "high" {
				userID := ""
				if det.ActorID != nil {
					userID = det.ActorID.String()
				}
				alertEngine.Evaluate(ctx, &alerting.AlertEvent{
					TenantID:  det.TenantID.String(),
					Action:    "itdr." + det.RuleID,
					UserID:    userID,
					Timestamp: time.Now(),
					Fields: map[string]any{
						"detection_id": det.ID,
						"rule_id":      det.RuleID,
						"severity":     sev,
						"title":        det.Title,
					},
				})
			}
		})
		log.Println("Audit Service: ITDR→Alert callback wired (critical+high detections)")
	}

	go func() {
		log.Printf("Audit Service: HTTP listening on %s", cfg.HTTPAddr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	// Set shutdown flag so health checks return 503.
	shutdown.New(&shutdown.Resources{HTTPServer: httpServer}).Execute()

	log.Println("Audit Service: shutting down...")
	// (#464 R259) GracefulStop is unbounded - a hung long-lived RPC would
	// block the resource teardown below forever. oauth's bounded pattern
	// (5s -> Stop) adopted fleet-wide.
	{
		done := make(chan struct{})
		go func() { grpcServer.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			grpcServer.Stop()
		}
	}
	if natsConsumer != nil {
		natsConsumer.Close()
	}
	if siemForwarder != nil {
		siemForwarder.Stop()
	}
	if alertNc != nil {
		alertNc.Close()
	}
	log.Println("Audit Service: stopped")
}

// middlewareInternalAuthConfigWhitelisted copies icfg with the relay
// whitelist (#233 R93 tranche 3) - health probes must stay unauthenticated.
func middlewareInternalAuthConfigWhitelisted(icfg middleware.InternalAuthConfig) middleware.InternalAuthConfig {
	icfg.Whitelist = []string{"/healthz", "/health", "/metrics", "/readyz", "/api/v1/audit/usage"}
	return icfg
}
