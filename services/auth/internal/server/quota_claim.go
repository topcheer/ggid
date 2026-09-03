package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// (#263 R107) tenant quota claim for the auth service. The identity service
// owns quota enforcement for user_count (#261 R106), but api_key_count was
// advertised (MaxAPIKeys, default 5) and enforced NOWHERE: the API key
// create path went straight from scope gate to insert, so a tenant could
// mint unlimited long-lived bearer credentials regardless of its plan, and
// the quota PUT guard compared new limits against a counter that no writer
// ever bumped (permanent 0). These helpers mirror the #261 pattern against
// the same shared tables (single-DB deployment: auth's DATABASE_URL points
// at the same PG instance as identity's).

// quotaAPIKeyLimit reads the tenant's MaxAPIKeys; a missing quota row falls
// back to identity's defaultQuota free-plan default (5) so tenants without
// an explicit row are not locked out, and read errors fail closed.
func (h *Handler) quotaAPIKeyLimit(ctx context.Context, tenantID string) (int, error) {
	var limit int
	err := h.pool.QueryRow(ctx,
		`SELECT max_api_keys FROM tenant_quotas WHERE tenant_id=$1`, tenantID).Scan(&limit)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 5, nil // mirror identity defaultQuota (free plan)
		}
		return 0, fmt.Errorf("quota read failed: %w", err)
	}
	return limit, nil
}

// quotaClaimAPIKey atomically reserves one api_key_count unit: increment +
// limit check in ONE statement. The WHERE guards the ON CONFLICT arm; the
// plain INSERT arm is guarded by the limit<1 pre-check (sa-147 lesson from
// #261: an explicit max=0 quota row must refuse even the first unit).
func (h *Handler) quotaClaimAPIKey(ctx context.Context, tenantID string, limit int) (bool, error) {
	if limit < 1 {
		return false, nil
	}
	rows, err := h.pool.Query(ctx,
		`INSERT INTO tenant_usage (tenant_id,metric,value,updated_at) VALUES ($1,'api_key_count',1,now())
		 ON CONFLICT (tenant_id,metric) DO UPDATE SET value=tenant_usage.value+1, updated_at=now()
		 WHERE tenant_usage.value + 1 <= $2
		 RETURNING value`,
		tenantID, limit)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	claimed := rows.Next()
	return claimed, rows.Err()
}

// quotaReleaseAPIKey compensates a failed key insert (-1). Over-counting is
// the fail-closed direction (the tenant loses one slot of headroom, never
// gains one), so a release failure is logged, not fatal.
func (h *Handler) quotaReleaseAPIKey(ctx context.Context, tenantID string) {
	// (#267 R109) WHERE value > 0: the release is defensive against the
	// counter going negative (fail-open direction) even if a future caller
	// double-releases.
	if _, err := h.pool.Exec(ctx,
		`INSERT INTO tenant_usage (tenant_id,metric,value,updated_at) VALUES ($1,'api_key_count',-1,now())
		 ON CONFLICT (tenant_id,metric) DO UPDATE SET value=tenant_usage.value-1, updated_at=now()
		 WHERE tenant_usage.value > 0`,
		tenantID); err != nil {
		slog.Warn("quota claim release failed", "tenant_id", tenantID, "error", err)
	}
}
