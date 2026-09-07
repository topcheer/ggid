// Package rls / hooks.go - pgxpool config helper for RLS safety hooks.
// This file is in package rls to avoid circular imports (pkg/db -> pkg/rls).
package rls

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplyRLSHooks configures AfterRelease on a pgxpool.Config to reset
// app.tenant_id to empty when connections are returned to the pool.
// This prevents cross-tenant data leakage between pooled connections.
//
// Call this before pgxpool.NewWithConfig():
//
//	cfg, _ := pgxpool.ParseConfig(url)
//	rls.ApplyRLSHooks(cfg)
//	pool, _ := pgxpool.NewWithConfig(ctx, cfg)
func ApplyRLSHooks(config *pgxpool.Config) {
	config.AfterRelease = func(c *pgx.Conn) bool {
		// (#R194, closes the R30 ledger nit) the hook signature has no ctx
		// slot, so the SET used a bare context.Background() with NO
		// deadline: pgxpool runs AfterRelease in its own goroutine, and a
		// dead peer (no RST/FIN) left that goroutine - and the puddle pool
		// slot it holds - stuck forever: neither Release nor Destroy ever
		// ran, and health checks only scan idle conns, so 20 black-holed
		// conns exhaust MaxConns permanently. Bounded now; on timeout err
		// != nil returns false, the pool Destroys the conn - a conn whose
		// tenant_id could not be cleared is never reused (fail-closed
		// preserved by construction).
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := c.Exec(rctx, "SET app.tenant_id = ''")
		return err == nil
	}
}
