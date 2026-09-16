package main

// (#718 F2 R34) tenants.plan resolver for the stage-2 token bucket: the
// limiter's TierOverrides (pro/enterprise) were structurally unreachable
// because WithTier had zero non-test callers. This resolver feeds the
// tenant's plan to the limiter for VERIFIED tenants only.

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type pgPlanResolver struct {
	dbURL string

	mu    sync.Mutex
	pool  *pgxpool.Pool
	cache sync.Map // tenantID -> planCacheEntry
}

type planCacheEntry struct {
	plan string
	ts   time.Time
}

const planCacheTTL = 60 * time.Second

func newPgPlanResolver(databaseURL string) *pgPlanResolver {
	return &pgPlanResolver{dbURL: databaseURL}
}

// TenantPlan returns the tenant's plan ("free"/"pro"/"enterprise") or "" on
// any failure - the limiter falls back to the free burst, which is the safe
// direction (never looser than entitled).
func (p *pgPlanResolver) TenantPlan(tenantID string) string {
	if c, ok := p.cache.Load(tenantID); ok {
		if e := c.(planCacheEntry); time.Since(e.ts) < planCacheTTL {
			return e.plan
		}
	}
	pool, err := p.getPool()
	if err != nil || pool == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A missing tenant row (deleted mid-request) yields "" -> free fallback.
	var plan string
	_ = pool.QueryRow(ctx, `SELECT plan FROM tenants WHERE id = $1::uuid`, tenantID).Scan(&plan)
	p.cache.Store(tenantID, planCacheEntry{plan: plan, ts: time.Now()})
	return plan
}

func (p *pgPlanResolver) getPool() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		return p.pool, nil
	}
	if p.dbURL == "" {
		return nil, nil // no DB configured - free-tier fallback
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, p.dbURL)
	if err != nil {
		log.Printf("Warning: plan resolver cannot init pool (free-tier fallback): %v", err)
		return nil, err
	}
	cfg := pool.Config()
	cfg.MaxConns = 2
	p.pool = pool
	return pool, nil
}

func (p *pgPlanResolver) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		p.pool.Close()
		p.pool = nil
	}
}
