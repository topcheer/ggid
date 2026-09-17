package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StartCAEScanner launches a background goroutine that periodically scans
// all active sessions and evaluates them against Conditional Access Policies.
// If a policy denies access, the session is revoked via the SessionRevocationManager.
//
// The scanner runs every 15 minutes by default. It can be cancelled via the
// provided context.
func (h *Handler) StartCAEScanner(ctx context.Context, pool *pgxpool.Pool, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Minute
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("goroutine panic", "location", "CAE scanner", "error", r)
			}
		}()
		slog.Info("CAE: background scanner started", "interval", interval)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				slog.Info("CAE: background scanner stopped")
				return
			case <-ticker.C:
				h.runCAESweep(ctx, pool)
			}
		}
	}()
}

// runCAESweep queries all active sessions and evaluates each against CAP policies.
func (h *Handler) runCAESweep(ctx context.Context, pool *pgxpool.Pool) {
	if pool == nil {
		return
	}

	// Query active sessions (not expired, within the last hour of activity).
	rows, err := pool.Query(ctx, `
		SELECT id, tenant_id, user_id,
		       COALESCE(ip_address::text, ''),
		       0
		FROM sessions
		WHERE expires_at > now()
		  AND revoked_at IS NULL
		  AND created_at > now() - interval '24 hours'
		LIMIT 500
	`)
	if err != nil {
		slog.Error("CAE: failed to query sessions", "error", err)
		return
	}
	defer rows.Close()

	evaluated := 0
	denied := 0

	for rows.Next() {
		var (
			sessionID uuid.UUID
			tenantID  uuid.UUID
			userID    string
			ipAddress string
			riskScore int
		)
		if err := rows.Scan(&sessionID, &tenantID, &userID, &ipAddress, &riskScore); err != nil {
			// (#863 R64) silent skip was a fail-open hole: a session that
			// should be denied/revoked escaped continuous evaluation forever.
			// Abort this sweep loudly - the operator sees the schema drift
			// instead of trusting an incomplete evaluation pass.
			slog.Error("CAE: session scan error - aborting sweep (sessions NOT fully evaluated)", "error", err)
			return
		}

		action := h.EvaluateSessionForCAE(ctx, tenantID, sessionID.String(), userID, ipAddress, riskScore)
		evaluated++

		if action == "deny" || action == "revoke" {
			denied++
			slog.Warn("CAE: session denied", "session_id", sessionID, "user_id", userID, "policy", action)

			// (#784 R31) Soft-revoke instead of hard DELETE: the refresh path
			// (grant_refresh) looks up sessions.revoked_at and its ErrNoRows
			// branch fails OPEN - deleting the row made this CAE deny
			// ineffective (revocation bypassed) and distorted active-session
			// stats. Row survival is the session-lifecycle invariant.
			if _, err := pool.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE id = $1`, sessionID); err != nil {
				slog.Error("CAE: failed to revoke session", "session_id", sessionID, "error", err)
			}

			// Publish session revocation event for other services.
			if h.auditPublisher != nil {
				h.publishAuditEventWithMeta(nil, "session.cae_revoke", "success",
					"session", sessionID.String(), sessionID,
					map[string]any{
						"user_id":    userID,
						"action":     action,
						"risk_score": riskScore,
						"ip_address": ipAddress,
					})
			}
		}
	}

	if evaluated > 0 {
		slog.Info("CAE: sweep completed", "evaluated", evaluated, "denied", denied)
	}
}
