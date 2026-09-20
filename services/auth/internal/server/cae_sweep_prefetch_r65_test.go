package server

// (R65) pins the CAE sweep N+1 fix: the tenant policy list is prefetched
// exactly once per DISTINCT tenant per sweep instead of once per session
// (the old shape re-fetched the same policy list ~500x per sweep plus one
// eval INSERT per session).
//
// Legs:
//  1. caeSessionTenants dedups in first-seen order.
//  2. caePrefetchTenantPolicies lists each distinct tenant exactly once
//     and records a nil (allow-only) entry on fetch error - fail-open,
//     the same semantics Evaluate had.
//  3. real PG (TEST_DATABASE_URL): end-to-end sweep over 3 sessions in
//     tenant A + 2 in tenant B with a Block policy in A only -> all 5
//     evaluated once each, A's sessions logged with policy_name, B's
//     logged allow.

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCAESessionTenants_DedupFirstSeenOrder(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	sessions := []caeSession{
		{tenant: a}, {tenant: b}, {tenant: a}, {tenant: b}, {tenant: a},
	}
	got := caeSessionTenants(sessions)
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("want [a,b] deduped in first-seen order, got %v", got)
	}
}

func TestCAEPrefetchTenantPolicies_OncePerTenantFailOpenPerTenant(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	calls := make(map[uuid.UUID]int)
	list := func(ctx context.Context, tenantID uuid.UUID) ([]*repository.ConditionalAccessPolicy, error) {
		calls[tenantID]++
		if tenantID == c {
			return nil, fmt.Errorf("fetch boom")
		}
		return []*repository.ConditionalAccessPolicy{{Name: "p", Enabled: true}}, nil
	}
	// Dedup happens in caeSessionTenants (as the sweep wires it); prefetch
	// is fed the deduped list.
	tenants := caeSessionTenants([]caeSession{
		{tenant: a}, {tenant: b}, {tenant: a}, {tenant: b}, {tenant: a},
	})
	got := caePrefetchTenantPolicies(context.Background(), list, append(tenants, c))
	for _, id := range []uuid.UUID{a, b, c} {
		if calls[id] != 1 {
			t.Fatalf("tenant %v listed %d times, want exactly 1 (dedup)", id, calls[id])
		}
	}
	if len(got[a]) != 1 || len(got[b]) != 1 {
		t.Fatalf("healthy tenants must carry their policies, got %+v", got)
	}
	if policies, ok := got[c]; !ok || policies != nil {
		t.Fatalf("failed tenant must have a nil allow-only entry (fail-open), got %+v ok=%v", policies, ok)
	}
}

func r65CAPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; CAE sweep end-to-end leg skipped")
	}
	p, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func r65CADB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := r65CAPool(t)
	ctx := context.Background()
	if err := repository.NewCAERepository(pool).EnsureSchema(ctx); err != nil {
		t.Fatalf("cae schema: %v", err)
	}
	if err := repository.NewConditionalAccessRepository(pool).EnsureSchema(ctx); err != nil {
		t.Fatalf("cap schema: %v", err)
	}
	return pool
}

func r65CASeed(t *testing.T, pool *pgxpool.Pool, tenant uuid.UUID, block bool, sessions int) {
	t.Helper()
	ctx := context.Background()
	if block {
		if _, err := pool.Exec(ctx, `
			INSERT INTO conditional_access_policies (id, tenant_id, name, conditions, action, priority, enabled)
			VALUES ($1, $2, 'r65-block-all', '{"risk_score_greater_than": -1}', 'block', 100, true)`,
			uuid.New(), tenant); err != nil {
			t.Fatalf("seed policy: %v", err)
		}
	}
	for i := 0; i < sessions; i++ {
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, tenant_id, user_id, token_hash, expires_at, created_at)
			VALUES ($1, $2, $3, $4, now() + interval '1 hour', now())`,
			uuid.New(), tenant, uuid.New(), "r65"+tenant.String()[:24]); err != nil {
			t.Fatalf("seed session: %v", err)
		}
	}
}

func TestCAESweep_EndToEndPrefetched(t *testing.T) {
	pool := r65CADB(t)
	ctx := context.Background()
	tenantA, tenantB := uuid.New(), uuid.New()
	for _, tenant := range []uuid.UUID{tenantA, tenantB} {
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM sessions WHERE tenant_id = $1`, tenant)
			_, _ = pool.Exec(ctx, `DELETE FROM cae_evaluations WHERE tenant_id = $1`, tenant)
			_, _ = pool.Exec(ctx, `DELETE FROM conditional_access_policies WHERE tenant_id = $1`, tenant)
		})
	}
	r65CASeed(t, pool, tenantA, true, 3)  // Block policy: every eval matches
	r65CASeed(t, pool, tenantB, false, 2) // no policies: allow

	// Sweep only sees sessions created in the last 24h - ours qualify.
	h := &Handler{
		caeRepo: repository.NewCAERepository(pool),
		capRepo: repository.NewConditionalAccessRepository(pool),
	}
	evaluated, denied := h.runCAESweep(ctx, pool)
	if evaluated != 5 {
		t.Fatalf("expected 5 evaluated (3+2), got %d", evaluated)
	}

	var blockLogged, allowLogged int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE action = 'block' AND policy_name = 'r65-block-all'),
		       count(*) FILTER (WHERE action = 'allow')
		FROM cae_evaluations WHERE tenant_id IN ($1, $2)`,
		tenantA, tenantB).Scan(&blockLogged, &allowLogged); err != nil {
		t.Fatalf("count evaluations: %v", err)
	}
	if blockLogged != 3 || allowLogged != 2 {
		t.Fatalf("want 3 block + 2 allow evaluations logged, got %d/%d", blockLogged, allowLogged)
	}
	_ = denied // sweep revokes only on deny/revoke actions; block logs but does not revoke (pre-R65 vocabulary)
}
