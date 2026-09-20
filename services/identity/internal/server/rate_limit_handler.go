package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// TenantRateLimit defines per-tenant API rate limits.
type TenantRateLimit struct {
	ID              uuid.UUID `json:"id"`
	TenantID        uuid.UUID `json:"tenant_id"`
	EndpointPattern string    `json:"endpoint_pattern"` // e.g. "/api/v1/*" or "/api/v1/auth/*"
	RPSLimit        int       `json:"rps_limit"`        // requests per second
	BurstLimit      int       `json:"burst_limit"`      // max burst
	Strategy        string    `json:"strategy"`         // "token_bucket" or "sliding_window"
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// rateLimitRepo manages tenant rate limit configs in PostgreSQL.
type rateLimitRepo struct {
	pool *pgxpool.Pool
	rdb  *redis.Client
}

func newRateLimitRepo(pool *pgxpool.Pool, rdb *redis.Client) *rateLimitRepo {
	return &rateLimitRepo{pool: pool, rdb: rdb}
}

func (r *rateLimitRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS tenant_rate_limits (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL,
			endpoint_pattern TEXT NOT NULL,
			rps_limit INT NOT NULL DEFAULT 100,
			burst_limit INT NOT NULL DEFAULT 200,
			strategy TEXT NOT NULL DEFAULT 'token_bucket',
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			UNIQUE(tenant_id, endpoint_pattern)
		);
		CREATE INDEX IF NOT EXISTS idx_rate_limits_tenant ON tenant_rate_limits(tenant_id, enabled);
	`)
	return err
}

func (r *rateLimitRepo) Upsert(ctx context.Context, rl *TenantRateLimit) error {
	if r.pool == nil {
		return nil
	}
	if rl.ID == uuid.Nil {
		rl.ID = uuid.New()
	}
	rl.UpdatedAt = time.Now()
	_, err := r.pool.Exec(ctx, `
		INSERT INTO tenant_rate_limits (id, tenant_id, endpoint_pattern, rps_limit, burst_limit, strategy, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now(), now())
		ON CONFLICT (tenant_id, endpoint_pattern) DO UPDATE SET
			rps_limit = EXCLUDED.rps_limit, burst_limit = EXCLUDED.burst_limit,
			strategy = EXCLUDED.strategy, enabled = EXCLUDED.enabled, updated_at = now()`,
		rl.ID, rl.TenantID, rl.EndpointPattern, rl.RPSLimit, rl.BurstLimit, rl.Strategy, rl.Enabled)
	return err
}

func (r *rateLimitRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*TenantRateLimit, error) {
	if r.pool == nil {
		return []*TenantRateLimit{}, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, tenant_id, endpoint_pattern, rps_limit, burst_limit, strategy, enabled, created_at, updated_at
		FROM tenant_rate_limits WHERE tenant_id = $1 ORDER BY endpoint_pattern`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*TenantRateLimit
	for rows.Next() {
		var rl TenantRateLimit
		if err := rows.Scan(&rl.ID, &rl.TenantID, &rl.EndpointPattern, &rl.RPSLimit, &rl.BurstLimit, &rl.Strategy, &rl.Enabled, &rl.CreatedAt, &rl.UpdatedAt); err != nil {
			continue
		}
		result = append(result, &rl)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *rateLimitRepo) Delete(ctx context.Context, id, tenantID uuid.UUID) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM tenant_rate_limits WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	return err
}

// CheckRateLimit evaluates the rate limit using Redis token bucket.
// Returns allowed=true if request is within limit, false if rate exceeded.
func (r *rateLimitRepo) CheckRateLimit(ctx context.Context, tenantID uuid.UUID, endpoint string) (allowed bool, retryAfter int) {
	if r.rdb == nil {
		return true, 0 // no Redis → allow
	}

	// Find matching config.
	limits, err := r.List(ctx, tenantID)
	if err != nil || len(limits) == 0 {
		return true, 0 // no config → allow
	}

	// Match endpoint against patterns.
	var matched *TenantRateLimit
	for _, rl := range limits {
		if !rl.Enabled {
			continue
		}
		if matchPattern(rl.EndpointPattern, endpoint) {
			matched = rl
			break
		}
	}
	if matched == nil {
		return true, 0
	}

	// Token bucket via Redis INCR with TTL.
	key := "ratelimit:" + tenantID.String() + ":" + matched.EndpointPattern
	count, err := r.rdb.Incr(ctx, key).Result()
	if err != nil {
		return true, 0 // Redis error → allow (fail open)
	}
	if count == 1 {
		// First request in window — set TTL to 1 second (sliding 1s window).
		r.rdb.Expire(ctx, key, time.Second)
	}
	if count > int64(matched.BurstLimit) {
		return false, 1 // retry after 1 second
	}
	return true, 0
}

// matchPattern checks if an endpoint matches a glob pattern.
// Supports * wildcard: "/api/v1/auth/*" matches "/api/v1/auth/login"
func matchPattern(pattern, endpoint string) bool {
	if pattern == "*" || pattern == "/*" {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return pattern == endpoint
	}
	// Convert glob to prefix match.
	prefix := strings.TrimSuffix(pattern, "*")
	return strings.HasPrefix(endpoint, prefix)
}

// --- API Handlers ---

func (h *HTTPHandler) handleRateLimits(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	path := r.URL.Path

	// (#97 R42) SECURITY: mutating tenant rate-limit rules is admin-only -
	// previously any authenticated user could write/delete rules, and with
	// no tenant context the client-supplied body tenant_id persisted
	// verbatim (cross-tenant rule injection once CheckRateLimit is wired).
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required to manage rate-limit rules")
			return
		}
	}

	// DELETE /api/v1/identity/tenants/{id}/rate-limits/{rule_id}
	if r.Method == http.MethodDelete {
		if tc == nil {
			// (#97 R42) No tenant context: previously a silent no-op 204.
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		parts := strings.Split(path, "/")
		// (#465 R259) malformed IDs used to fall through to 204 - silent
		// fake success masking client bugs and repo miswiring.
		if len(parts) < 2 {
			writeJSONError(w, http.StatusBadRequest, "malformed rule id")
			return
		}
		ruleID, err := uuid.Parse(parts[len(parts)-1])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "malformed rule id")
			return
		}
		if h.rateLimitRepo == nil {
			writeJSONError(w, http.StatusInternalServerError, "rate limit store unavailable")
			return
		}
		if derr := h.rateLimitRepo.Delete(r.Context(), ruleID, tc.TenantID); derr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to delete rule")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	switch r.Method {
	case http.MethodPost:
		var rl TenantRateLimit
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&rl); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if tc == nil {
			// (#97 R42) Never persist the body's tenant_id - without a
			// validated tenant context the request is cross-tenant injection.
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		rl.TenantID = tc.TenantID
		if rl.EndpointPattern == "" {
			writeJSONError(w, http.StatusBadRequest, "endpoint_pattern required")
			return
		}
		if rl.RPSLimit <= 0 {
			rl.RPSLimit = 100
		}
		if rl.BurstLimit <= 0 {
			rl.BurstLimit = rl.RPSLimit * 2
		}
		if rl.Strategy == "" {
			rl.Strategy = "token_bucket"
		}
		// (#603 R35) floor-only family (#573 E2 sibling): clamp so a tenant
		// config cannot become a disable-limiter switch.
		if rl.RPSLimit > 10000 {
			rl.RPSLimit = 10000
		}
		if rl.BurstLimit > 100000 {
			rl.BurstLimit = 100000
		}
		rl.Enabled = true
		if h.rateLimitRepo != nil {
			if err := h.rateLimitRepo.Upsert(r.Context(), &rl); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		writeJSON(w, http.StatusCreated, rl)
	case http.MethodGet:
		var limits []*TenantRateLimit
		if h.rateLimitRepo != nil && tc != nil {
			var err error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
			limits, err = h.rateLimitRepo.List(r.Context(), tc.TenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to load rate limits")
				return
			}
		}
		if limits == nil {
			limits = []*TenantRateLimit{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rate_limits": limits, "total": len(limits)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// SetRateLimitRepo injects the rate limit repository.
func (h *HTTPHandler) SetRateLimitRepo(repo *rateLimitRepo) {
	h.rateLimitRepo = repo
}

// suppress unused
var _ sync.RWMutex
