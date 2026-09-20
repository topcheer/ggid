package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ggid/ggid/services/auth/internal/repository"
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
				// (#498 R286 pattern, R44) per-iteration recover: with only
				// the top-level recover, a single panicking sweep killed the
				// scanner goroutine permanently - continuous access
				// evaluation silently stopped until process restart while
				// everything else kept running.
				caeSweepTick(func() { _, _ = h.runCAESweep(ctx, pool) })
			}
		}
	}()
}

// caePanicsTotal counts recovered scanner-tick panics (ops signal + test
// observable).
var caePanicsTotal atomic.Int64

// caeSweepTick runs one scanner sweep with per-iteration panic recovery so a
// single panicking sweep cannot kill the CAE scanner loop.
func caeSweepTick(sweep func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("CAE scanner tick panicked (loop continues)", "error", r)
			caePanicsTotal.Add(1)
		}
	}()
	sweep()
}

// caeSession is one drained row of the CAE sweep's bounded session batch.
type caeSession struct {
	id        uuid.UUID
	tenant    uuid.UUID
	userID    string
	ipAddress string
	riskScore int
}

// runCAESweep queries all active sessions and evaluates each against CAP policies.
// (#949 R55) returns (evaluated, denied) so the manual sweep endpoint can
// report the same real counts the cron logs.
func (h *Handler) runCAESweep(ctx context.Context, pool *pgxpool.Pool) (int, int) {
	if pool == nil {
		return 0, 0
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
		return 0, 0
	}
	defer rows.Close()

	// (R65 N+1) Drain the bounded session batch first (LIMIT 500 above),
	// then prefetch each DISTINCT tenant's policy list exactly once. The
	// old shape evaluated per session inside the cursor loop, and every
	// evaluation re-fetched the tenant's full policy table plus one eval
	// INSERT - sessions concentrate in few tenants, so the same policy
	// list was re-queried hundreds of times per sweep (~1001 serial
	// round-trips), and the manual /cae/run endpoint ran the whole sweep
	// synchronously inside an HTTP request.
	sessions := make([]caeSession, 0, 500)
	for rows.Next() {
		var s caeSession
		if err := rows.Scan(&s.id, &s.tenant, &s.userID, &s.ipAddress, &s.riskScore); err != nil {
			// (#863 R64) silent skip was a fail-open hole: a session that
			// should be denied/revoked escaped continuous evaluation forever.
			// Abort this sweep loudly - the operator sees the schema drift
			// instead of trusting an incomplete evaluation pass.
			slog.Error("CAE: session scan error - aborting sweep (sessions NOT fully evaluated)", "error", err)
			return 0, 0
		}
		sessions = append(sessions, s)
	}
	// (#965 R61) #863 made scan errors abort the sweep loudly, but a
	// mid-iteration disconnect still exited the loop "normally" - remaining
	// sessions escaped evaluation while the sweep reported completion.
	if err := rows.Err(); err != nil {
		slog.Error("CAE: session rows error - aborting sweep (sessions NOT fully evaluated)", "error", err)
		return 0, 0
	}
	rows.Close()

	// Prefetch once per distinct tenant (fail-open per tenant on error).
	var policiesByTenant map[uuid.UUID][]*repository.ConditionalAccessPolicy
	if h.capRepo != nil {
		policiesByTenant = caePrefetchTenantPolicies(ctx, h.capRepo.ListByTenant, caeSessionTenants(sessions))
	} else {
		policiesByTenant = map[uuid.UUID][]*repository.ConditionalAccessPolicy{}
	}

	evaluated := 0
	denied := 0

	for _, s := range sessions {
		var action string
		if h.capRepo == nil {
			action = "allow" // capRepo nil: allow without logging (pre-R65 shape)
		} else {
			action = h.evaluateSessionAgainstPolicies(ctx, s.tenant, s.id.String(), s.userID, s.ipAddress, s.riskScore, policiesByTenant[s.tenant])
		}
		evaluated++

		if action == "deny" || action == "revoke" {
			denied++
			slog.Warn("CAE: session denied", "session_id", s.id, "user_id", s.userID, "policy", action)

			// (#784 R31) Soft-revoke instead of hard DELETE: the refresh path
			// (grant_refresh) looks up sessions.revoked_at and its ErrNoRows
			// branch fails OPEN - deleting the row made this CAE deny
			// ineffective (revocation bypassed) and distorted active-session
			// stats. Row survival is the session-lifecycle invariant.
			if _, err := pool.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE id = $1`, s.id); err != nil {
				slog.Error("CAE: failed to revoke session", "session_id", s.id, "error", err)
			}

			// Publish session revocation event for other services.
			if h.auditPublisher != nil {
				// (sa-51 R44) nil *http.Request was a guaranteed nil-deref
				// panic inside publishAuditEventWithMeta (r.Context(),
				// r.RemoteAddr, r.UserAgent) on the FIRST denied session -
				// historically the exact vector that killed the scanner
				// sweep. Synthesize a context-carrying request instead.
				h.publishAuditEventWithMeta((&http.Request{}).WithContext(ctx),
					"session.cae_revoke", "success",
					"session", s.id.String(), s.id,
					map[string]any{
						"user_id":    s.userID,
						"action":     action,
						"risk_score": s.riskScore,
						"ip_address": s.ipAddress,
					})
			}
		}
	}

	if evaluated > 0 {
		slog.Info("CAE: sweep completed", "evaluated", evaluated, "denied", denied)
	}
	return evaluated, denied
}

// caePolicyLister is the seam the prefetch test counts through; production
// wiring passes (*ConditionalAccessRepository).ListByTenant.
type caePolicyLister func(ctx context.Context, tenantID uuid.UUID) ([]*repository.ConditionalAccessPolicy, error)

// caeSessionTenants returns the distinct tenant IDs of a drained session
// batch in first-seen order.
func caeSessionTenants(sessions []caeSession) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(sessions))
	tenants := make([]uuid.UUID, 0, len(sessions))
	for _, s := range sessions {
		if _, ok := seen[s.tenant]; ok {
			continue
		}
		seen[s.tenant] = struct{}{}
		tenants = append(tenants, s.tenant)
	}
	return tenants
}

// caePrefetchTenantPolicies loads each tenant's policy list exactly once.
// A fetch error records the tenant with nil policies: EvaluateAgainst(nil)
// -> allow, matching the fail-open semantics Evaluate already had on
// ListByTenant error.
func caePrefetchTenantPolicies(ctx context.Context, list caePolicyLister, tenants []uuid.UUID) map[uuid.UUID][]*repository.ConditionalAccessPolicy {
	out := make(map[uuid.UUID][]*repository.ConditionalAccessPolicy, len(tenants))
	for _, tid := range tenants {
		policies, err := list(ctx, tid)
		if err != nil {
			slog.Warn("CAE: policy prefetch failed - tenant sessions evaluate as allow (fail-open)", "tenant", tid, "error", err)
			policies = nil
		}
		out[tid] = policies
	}
	return out
}
