package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// QuickstartRequest is the body for POST /api/v1/system/quickstart.
type QuickstartRequest struct {
	AdminUsername string `json:"admin_username"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
	TenantName    string `json:"tenant_name"`
}

// QuickstartResponse contains everything needed to start using GGID immediately.
type QuickstartResponse struct {
	Status            string   `json:"status"`
	TenantID          string   `json:"tenant_id"`
	AdminUserID       string   `json:"admin_user_id"`
	AdminUsername     string   `json:"admin_username"`
	OAuthClientID     string   `json:"oauth_client_id"`
	OAuthClientSecret string   `json:"oauth_client_secret"`
	SampleCurl        []string `json:"sample_curl"`
	NextSteps         []string `json:"next_steps"`
}

// quickstartState tracks whether the system has been initialized (in-memory).
// In production this would check the database for existing users/tenants.
var (
	quickstartInitialized bool
	quickstartOnce        sync.Once
	quickstartMu          sync.RWMutex
)

// handleQuickstart performs one-click initialization of the entire GGID system.
// POST /api/v1/system/quickstart
//
// Creates: admin user, default tenant, default roles, sample OAuth client.
// Idempotent: if already initialized, returns current status.
func (gw *Gateway) handleQuickstart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeGatewayJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Idempotent: if already initialized, return existing state.
	quickstartMu.RLock()
	initialized := quickstartInitialized
	quickstartMu.RUnlock()
	if initialized {
		writeGatewayJSON(w, http.StatusOK, QuickstartResponse{
			Status:        "already_initialized",
			AdminUsername: "admin",
			NextSteps: []string{
				"POST /api/v1/auth/verify with admin credentials to get a fresh token",
				"GET /api/v1/webhooks/events/catalog to see subscribable events",
			},
		})
		return
	}

	var req QuickstartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		// If body is empty, use defaults.
		req = QuickstartRequest{
			AdminUsername: "admin",
			AdminEmail:    "admin@localhost",
			AdminPassword: "",
		}
	}

	// Apply defaults.
	if req.AdminUsername == "" {
		req.AdminUsername = "admin"
	}
	if req.AdminEmail == "" {
		req.AdminEmail = "admin@localhost"
	}
	if req.AdminPassword == "" {
		// Generate a random password for convenience.
		req.AdminPassword = "Admin@" + uuid.New().String()[:8]
	}
	if len(req.AdminPassword) < 8 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_password must be at least 8 characters")
		return
	}
	if req.TenantName == "" {
		req.TenantName = "Default Organization"
	}

	// (#111 R47) SECURITY/INTEGRITY: this handler previously fabricated
	// credentials (random UUIDs + a sec_ secret registered nowhere) and
	// permanently set quickstartInitialized BEFORE any work, 409-locking
	// the real bootstrap while creating nothing. Honest failure until a
	// real implementation exists (#53 fabricated-stub family); the flag
	// is never set here. Use POST /api/v1/system/bootstrap instead.
	writeGatewayJSONError(w, r, http.StatusNotImplemented,
		"quickstart is not implemented; use POST /api/v1/system/bootstrap")
}

// SystemStatus represents the overall system state.
type SystemStatus struct {
	Initialized      bool   `json:"initialized"`
	Version          string `json:"version"`
	Uptime           string `json:"uptime"`
	UserCount        int    `json:"user_count"`
	TenantCount      int    `json:"tenant_count"`
	OAuthClientCount int    `json:"oauth_client_count"`
	Database         string `json:"database"`
	Redis            string `json:"redis"`
	NATS             string `json:"nats"`
	// (#860 R61) the health checker probes route backends' /readyz - it has
	// no database/redis/nats probes. Backends carries the honest aggregate
	// instead of misattributing backend failures to Database.
	Backends string `json:"backends"`
}

var systemStartTime = time.Now()

// handleSystemStatus returns the current system initialization status.
// GET /api/v1/system/status
func (gw *Gateway) handleSystemStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeGatewayJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Determine initialization state from the (#323 R136) criterion: a
	// tenant exists AND an admin holds a granted admin role. The flag is
	// only a positive cache of that criterion (set here or when a bootstrap
	// completes). It previously also cached "a tenant exists" via
	// firstTenantID, which reported a tenant with zero granted admins as
	// initialized - and the same flag then 409-locked bootstrap. A probe
	// error keeps the cached value (never upgrades false -> true).
	quickstartMu.RLock()
	initialized := quickstartInitialized
	quickstartMu.RUnlock()
	if !initialized {
		tenantCount, grantedAdmins, err := gw.bootstrapDBState(r.Context())
		if err == nil && tenantCount > 0 && grantedAdmins > 0 {
			initialized = true
			quickstartMu.Lock()
			quickstartInitialized = true
			quickstartMu.Unlock()
		}
	}

	status := SystemStatus{
		Initialized: initialized,
		Version:     "v1.0-beta",
		Uptime:      time.Since(systemStartTime).Round(time.Second).String(),
	}

	if initialized {
		status.UserCount = 1
		status.TenantCount = 1
	}

	if gw.healthChecker != nil {
		checkResult := gw.healthChecker.CheckAll(r.Context())
		// (#860 R61) the old code fabricated "connected" for database/redis/
		// nats (none of which the checker probes) and then misattributed ANY
		// unhealthy backend to Database ("auth down" read as "db degraded").
		// Honest shape: infra unprobed = unknown, backend aggregate separate.
		status.Database = "unknown"
		status.Redis = "unknown"
		status.NATS = "unknown"
		unhealthy := 0
		for _, svc := range checkResult.Services {
			if svc.Status != "healthy" {
				unhealthy++
			}
		}
		if unhealthy == 0 {
			status.Backends = "healthy"
		} else {
			status.Backends = fmt.Sprintf("degraded (%d backend(s) unhealthy - see /api/v1/system/health)", unhealthy)
		}
	} else {
		status.Database = "unknown"
		status.Redis = "unknown"
		status.NATS = "unknown"
		status.Backends = "unknown"
	}

	writeGatewayJSON(w, http.StatusOK, status)
}

// ensure strings import is used.
var (
	errBootstrapDBUnreachable = errors.New("bootstrap state: database unreachable")
	errBootstrapDBUnreadable  = errors.New("bootstrap state: database unreadable")
)

// bootstrapDBState probes the (#323 R136) initialization criterion from the
// database: initialized = a tenant exists AND an admin holds a granted admin
// role. A tenant with ZERO granted admins is an INCOMPLETE bootstrap (e.g.
// register succeeded then the provisioning tx failed/rolled back) and must
// not be reported as initialized. An empty DSN counts as unreachable.
// Callers treat any error as "unknown" and fail closed; the sentinels let
// the bootstrap handler keep its distinct unreachable/unreadable diagnostics.
func (gw *Gateway) bootstrapDBState(ctx context.Context) (tenantCount, grantedAdmins int, err error) {
	var dbURL string
	if gw.cfg != nil {
		dbURL = gw.cfg.DatabaseURL
	}
	if dbURL == "" {
		return 0, 0, errBootstrapDBUnreachable
	}
	// Short timeout so an unauthenticated /system/status probe cannot pin
	// connections on a slow DB (same bound the old tenant probe used).
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %w", errBootstrapDBUnreachable, err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM tenants),
		        (SELECT count(*) FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE r.key IN ('platform:admin','tenant:admin'))`).Scan(&tenantCount, &grantedAdmins); err != nil {
		return 0, 0, fmt.Errorf("%w: %w", errBootstrapDBUnreadable, err)
	}
	return tenantCount, grantedAdmins, nil
}
