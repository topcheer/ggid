package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TenantQuota defines per-tenant resource limits.
type TenantQuota struct {
	TenantID       string `json:"tenant_id"`
	Plan           string `json:"plan"` // free, pro, enterprise
	MaxUsers       int    `json:"max_users"`
	MaxAPIKeys     int    `json:"max_api_keys"`
	MaxSessions    int    `json:"max_sessions"`
	MaxStorageMB   int    `json:"max_storage_mb"`
	MaxAPICallsDay int    `json:"max_api_calls_per_day"`
}

// TenantUsage tracks current resource consumption.
type TenantUsage struct {
	UserCount     int `json:"user_count"`
	APIKeyCount   int `json:"api_key_count"`
	SessionCount  int `json:"session_count"`
	StorageMB     int `json:"storage_mb"`
	APICallsToday int `json:"api_calls_today"`
}

// quotaRepo manages tenant quotas + usage in PostgreSQL.
type quotaRepo struct {
	pool *pgxpool.Pool
}

func newQuotaRepo(pool *pgxpool.Pool) *quotaRepo {
	return &quotaRepo{pool: pool}
}

func (r *quotaRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS tenant_quotas (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id TEXT NOT NULL UNIQUE, plan TEXT DEFAULT 'free',
			max_users INT DEFAULT 100, max_api_keys INT DEFAULT 5,
			max_sessions INT DEFAULT 50, max_storage_mb INT DEFAULT 1024,
			max_api_calls_per_day INT DEFAULT 10000,
			created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS tenant_usage (
			tenant_id TEXT NOT NULL, metric TEXT NOT NULL,
			value INT NOT NULL DEFAULT 0,
			updated_at TIMESTAMPTZ DEFAULT now(),
			PRIMARY KEY (tenant_id, metric)
		);
	`)
	return err
}

func (r *quotaRepo) GetQuota(ctx context.Context, tenantID string) (*TenantQuota, error) {
	if r.pool == nil {
		return defaultQuota(tenantID), nil
	}
	q := &TenantQuota{TenantID: tenantID}
	err := r.pool.QueryRow(ctx,
		`SELECT plan,max_users,max_api_keys,max_sessions,max_storage_mb,max_api_calls_per_day FROM tenant_quotas WHERE tenant_id=$1`,
		tenantID,
	).Scan(&q.Plan, &q.MaxUsers, &q.MaxAPIKeys, &q.MaxSessions, &q.MaxStorageMB, &q.MaxAPICallsDay)
	if err != nil {
		// (#157 R64) a MISSING row is the legitimate default-quota case;
		// any other error must surface - swallowing it used to degrade every
		// tenant to the free plan on DB hiccups (and CheckQuota downstream).
		if stderrors.Is(err, pgx.ErrNoRows) {
			return defaultQuota(tenantID), nil
		}
		return nil, err
	}
	return q, nil
}

func (r *quotaRepo) UpsertQuota(ctx context.Context, q *TenantQuota) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO tenant_quotas (tenant_id,plan,max_users,max_api_keys,max_sessions,max_storage_mb,max_api_calls_per_day) VALUES ($1,$2,$3,$4,$5,$6,$7)
		 ON CONFLICT (tenant_id) DO UPDATE SET plan=EXCLUDED.plan,max_users=EXCLUDED.max_users,max_api_keys=EXCLUDED.max_api_keys,max_sessions=EXCLUDED.max_sessions,max_storage_mb=EXCLUDED.max_storage_mb,max_api_calls_per_day=EXCLUDED.max_api_calls_per_day,updated_at=now()`,
		q.TenantID, q.Plan, q.MaxUsers, q.MaxAPIKeys, q.MaxSessions, q.MaxStorageMB, q.MaxAPICallsDay)
	return err
}

func (r *quotaRepo) GetUsage(ctx context.Context, tenantID string) (*TenantUsage, error) {
	if r.pool == nil {
		return &TenantUsage{}, nil
	}
	usage := &TenantUsage{}
	metrics := map[string]*int{"user_count": &usage.UserCount, "api_key_count": &usage.APIKeyCount, "session_count": &usage.SessionCount, "storage_mb": &usage.StorageMB, "api_calls_today": &usage.APICallsToday}
	// (#157 R64) was 5 sequential single-metric point queries with every
	// Scan error discarded - DB degradation read as usage=0, and CheckQuota
	// compares that zero against the limit = fail-open quota bypass.
	// Single ANY() round trip; a missing row is simply an untouched metric.
	rows, err := r.pool.Query(ctx,
		`SELECT metric, value FROM tenant_usage WHERE tenant_id=$1 AND metric = ANY($2)`,
		tenantID, []string{"user_count", "api_key_count", "session_count", "storage_mb", "api_calls_today"})
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var metric string
		var val int
		if err := rows.Scan(&metric, &val); err != nil {
			return nil, err
		}
		if ptr, ok := metrics[metric]; ok {
			*ptr = val
		}
	}
	return usage, rows.Err()
}

func (r *quotaRepo) IncrementUsage(ctx context.Context, tenantID, metric string, delta int) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO tenant_usage (tenant_id,metric,value) VALUES ($1,$2,$3) ON CONFLICT (tenant_id,metric) DO UPDATE SET value=tenant_usage.value+EXCLUDED.value,updated_at=now()`,
		tenantID, metric, delta)
	return err
}

// ClaimUsage (#261 R106) atomically reserves one unit of a metric: the
// increment and the limit comparison happen in ONE statement, so N
// concurrent creators at remaining=1 cannot all pass (the old
// CheckQuota-then-create-then-increment sequence raced and left the
// counter permanently wrong whenever the trailing increment failed).
// Returns (claimed, err); claimed=false means the tenant is at its limit.
func (r *quotaRepo) ClaimUsage(ctx context.Context, tenantID, metric string, limit int) (bool, error) {
	if r.pool == nil {
		return true, nil
	}
	// (sa-147) a limit < 1 must refuse even the very first unit: the plain
	// INSERT arm below bypasses the ON CONFLICT WHERE for tenants with no
	// usage row yet (an explicit max_users=0 quota row would allow 1 user).
	if limit < 1 {
		return false, nil
	}
	// The INSERT arm covers the first unit (value 1 <= any sane limit >= 1);
	// the ON CONFLICT arm only bumps when the result stays within the limit,
	// otherwise the statement returns zero rows.
	rows, err := r.pool.Query(ctx,
		`INSERT INTO tenant_usage (tenant_id,metric,value,updated_at) VALUES ($1,$2,1,now())
		 ON CONFLICT (tenant_id,metric) DO UPDATE SET value=tenant_usage.value+1, updated_at=now()
		 WHERE tenant_usage.value + 1 <= $3
		 RETURNING value`,
		tenantID, metric, limit)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	claimed := rows.Next()
	return claimed, rows.Err()
}

// ClaimLimit returns the configured limit for a metric (fail-closed on
// read errors) - ClaimUsage needs it up front because the claim IS the
// check.
func (r *quotaRepo) ClaimLimit(ctx context.Context, tenantID, metric string) (int, error) {
	quota, err := r.GetQuota(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("quota read failed: %w", err)
	}
	switch metric {
	case "user_count":
		return quota.MaxUsers, nil
	case "api_key_count":
		return quota.MaxAPIKeys, nil
	case "session_count":
		return quota.MaxSessions, nil
	default:
		return 0, fmt.Errorf("untracked metric: %s", metric)
	}
}

// CheckQuota verifies if a resource creation is within limits.
// Returns (allowed, remaining, error).
func (r *quotaRepo) CheckQuota(ctx context.Context, tenantID, metric string) (bool, int, error) {
	quota, err := r.GetQuota(ctx, tenantID)
	if err != nil {
		return false, 0, fmt.Errorf("quota read failed: %w", err)
	}
	usage, err := r.GetUsage(ctx, tenantID)
	if err != nil {
		// (#157 R64) usage-read failure used to read as 0 = always allow;
		// callers now fail closed on the returned error.
		return false, 0, fmt.Errorf("usage read failed: %w", err)
	}
	var limit, current int
	switch metric {
	case "user_count":
		limit = quota.MaxUsers
		current = usage.UserCount
	case "api_key_count":
		limit = quota.MaxAPIKeys
		current = usage.APIKeyCount
	case "session_count":
		limit = quota.MaxSessions
		current = usage.SessionCount
	default:
		return true, -1, nil // untracked metric
	}
	remaining := limit - current
	return remaining > 0, remaining, nil
}

func defaultQuota(tenantID string) *TenantQuota {
	return &TenantQuota{TenantID: tenantID, Plan: "free", MaxUsers: 100, MaxAPIKeys: 5, MaxSessions: 50, MaxStorageMB: 1024, MaxAPICallsDay: 10000}
}

// --- Plan Tiers ---

func QuotaForPlan(plan string) *TenantQuota {
	switch strings.ToLower(plan) {
	case "pro":
		return &TenantQuota{Plan: "pro", MaxUsers: 1000, MaxAPIKeys: 50, MaxSessions: 500, MaxStorageMB: 10240, MaxAPICallsDay: 100000}
	case "enterprise":
		return &TenantQuota{Plan: "enterprise", MaxUsers: 999999, MaxAPIKeys: 999999, MaxSessions: 999999, MaxStorageMB: 999999, MaxAPICallsDay: 9999999}
	default:
		return &TenantQuota{Plan: "free", MaxUsers: 100, MaxAPIKeys: 5, MaxSessions: 50, MaxStorageMB: 1024, MaxAPICallsDay: 10000}
	}
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleTenantQuota(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimPrefix(r.URL.Path, "/api/v1/quotas/")
	if tenantID == "" {
		writeJSONError(w, http.StatusBadRequest, "tenant_id required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		var quota *TenantQuota
		var usage *TenantUsage
		if h.quotaRepo != nil {
			var qerr, uerr error
			quota, qerr = h.quotaRepo.GetQuota(r.Context(), tenantID)
			usage, uerr = h.quotaRepo.GetUsage(r.Context(), tenantID)
			if qerr != nil || uerr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "quota service unavailable")
				return
			}
		} else {
			quota = defaultQuota(tenantID)
			usage = &TenantUsage{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"quota": quota, "usage": usage})
	case http.MethodPut, http.MethodPost:
		// SECURITY (#209 R81, latent): quota writes are the abuse-control
		// layer - tenant:admin may only edit their OWN tenant; only
		// platform:admin may edit any. Unrouted at the gateway today, but
		// the OpenAPI documents the path: gate before routing ever lands.
		if !quotaWriteAllowed(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required (platform:admin for cross-tenant)")
			return
		}
		var req struct {
			Plan           string `json:"plan"`
			MaxUsers       int    `json:"max_users"`
			MaxAPIKeys     int    `json:"max_api_keys"`
			MaxSessions    int    `json:"max_sessions"`
			MaxStorageMB   int    `json:"max_storage_mb"`
			MaxAPICallsDay int    `json:"max_api_calls_per_day"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		q := &TenantQuota{TenantID: tenantID}
		if req.Plan != "" {
			planDefaults := QuotaForPlan(req.Plan)
			q = planDefaults
			q.TenantID = tenantID
		} else {
			q.MaxUsers = req.MaxUsers
			q.MaxAPIKeys = req.MaxAPIKeys
			q.MaxSessions = req.MaxSessions
			q.MaxStorageMB = req.MaxStorageMB
			q.MaxAPICallsDay = req.MaxAPICallsDay
		}
		if h.quotaRepo != nil {
			// (#157 R64) guard against lowering a limit below live usage -
			// it stranded existing resources above quota with no signal.
			curUsage, uerr := h.quotaRepo.GetUsage(r.Context(), tenantID)
			if uerr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "quota usage unavailable")
				return
			}
			if q.MaxUsers < curUsage.UserCount || q.MaxAPIKeys < curUsage.APIKeyCount || q.MaxSessions < curUsage.SessionCount {
				writeJSONError(w, http.StatusConflict, "new limits below current usage")
				return
			}
			if err := h.quotaRepo.UpsertQuota(r.Context(), q); err != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "failed to persist quota")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "quota": q})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) SetQuotaRepo(repo *quotaRepo) {
	h.quotaRepo = repo
}

// quotaWriteAllowed enforces (#209 R81): platform:admin may write any
// tenant's quota; tenant:admin only their own (tc.TenantID from the
// gateway-verified context); everyone else 403.
func quotaWriteAllowed(r *http.Request) bool {
	scopes := r.Header.Get("X-Scopes")
	isPlatform, isTenant := false, false
	for _, sc := range strings.Split(scopes, ",") {
		switch strings.TrimSpace(sc) {
		case "platform:admin":
			isPlatform = true
		case "tenant:admin":
			isTenant = true
		}
	}
	if isPlatform {
		return true
	}
	if !isTenant {
		return false
	}
	target := strings.TrimPrefix(r.URL.Path, "/api/v1/quotas/")
	tc, err := ggidtenant.FromContext(r.Context())
	return err == nil && tc != nil && tc.TenantID.String() == target
}
