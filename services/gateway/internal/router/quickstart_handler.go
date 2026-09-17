package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

	// Determine initialization state: check if any tenant exists in DB.
	quickstartMu.RLock()
	initialized := quickstartInitialized
	quickstartMu.RUnlock()
	if !initialized {
		// Direct DB check: if tenants table is empty, system is not initialized.
		tenantID := gw.firstTenantID()
		if tenantID != "" {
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
var _ = strings.Contains

// firstTenantID returns the first tenant UUID from the DB (for init probing).
// Returns empty string if no tenant exists or DB is unavailable.
func (gw *Gateway) firstTenantID() string {
	if gw.cfg == nil {
		return ""
	}
	dbURL := gw.cfg.DatabaseURL
	if dbURL == "" {
		return ""
	}
	// Cache the tenant ID to avoid connecting on every request.
	gw.mu.RLock()
	cached := gw.cachedTenantID
	gw.mu.RUnlock()
	if cached != "" {
		return cached
	}

	// Use a short timeout to avoid connection exhaustion under load.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return ""
	}
	defer conn.Close(ctx)
	var id string
	_ = conn.QueryRow(ctx,
		`SELECT id::text FROM tenants ORDER BY created_at LIMIT 1`).Scan(&id)

	if id != "" {
		gw.mu.Lock()
		gw.cachedTenantID = id
		gw.mu.Unlock()
	}
	return id
}
