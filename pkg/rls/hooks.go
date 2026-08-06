// Package rls / hooks.go - pgxpool config helper for RLS safety hooks.
// This file is in package rls to avoid circular imports (pkg/db -> pkg/rls).
package rls

import (
	"context"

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
		_, err := c.Exec(context.Background(), "SET app.tenant_id = ''")
		return err == nil
	}
}
