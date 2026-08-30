// Package rls provides Row-Level Security helpers for PostgreSQL multi-tenant
// isolation. It bridges the application-level tenant context (pkg/tenant) with
// PostgreSQL's SET LOCAL app.tenant_id mechanism used by RLS policies.
//
// Usage:
//
//	// Wrap a transaction with tenant context:
//	tx, err := rls.BeginTxWithTenant(ctx, pool)
//	if err != nil { ... }
//	defer tx.Rollback(ctx)
//	// All queries in this tx are automatically RLS-filtered
//
//	// Or wrap a single query without explicit tx:
//	rows, err := rls.WithTenantQuery(ctx, pool, "SELECT * FROM users", args...)
//
// Pool connections are automatically sanitized via AfterRelease hooks set in pkg/db.
package rls

import (
	"context"
	"fmt"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// tenantSessionVar is the PostgreSQL setting used by all RLS policies.
const tenantSessionVar = "app.tenant_id"

// BeginTxWithTenant begins a transaction and sets app.tenant_id from the
// context's tenant.Context. If the context has no tenant (system/admin
// operations), the transaction proceeds without RLS enforcement - this is
// intentional for cross-tenant operations like migrations and seeding.
//
// The caller is responsible for Commit or Rollback.
func BeginTxWithTenant(ctx context.Context, pool *pgxpool.Pool, opts ...pgx.TxOptions) (pgx.Tx, error) {
	tx, err := pool.BeginTx(ctx, txOptions(opts))
	if err != nil {
		return nil, fmt.Errorf("rls: begin tx: %w", err)
	}

	if err := setTenantOnTx(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}

	return tx, nil
}

// WithTenantQuery executes a query with RLS enforcement. If the context
// contains a tenant, it wraps the query in a short transaction to set
// app.tenant_id before executing. If no tenant is present, it executes
// directly on the pool (system-level queries).
//
// Prefer BeginTxWithTenant for multi-statement operations to avoid
// per-query transaction overhead.
func WithTenantQuery(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) (pgx.Rows, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return pool.Query(ctx, sql, args...)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("rls: begin read-only tx: %w", err)
	}

	if err := setTenantOnTx(ctx, tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx)) // (#32) detached: request ctx may be the failure cause
		return nil, err
	}

	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx)) // (#32)
		return nil, err
	}

	// Wrap rows so that Close also commits/rolls back the tx.
	return &rlsRows{Rows: rows, tx: tx, ctx: ctx}, nil
}

// WithTenantQueryRow executes a query returning a single row with RLS
// enforcement. See WithTenantQuery for behavior details.
func WithTenantQueryRow(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) pgx.Row {
	tc, err := tenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return pool.QueryRow(ctx, sql, args...)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorRow{err: fmt.Errorf("rls: begin tx: %w", err)}
	}

	if err := setTenantOnTx(ctx, tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx)) // (#32)
		return errorRow{err: err}
	}

	return &rlsRow{Row: tx.QueryRow(ctx, sql, args...), tx: tx, ctx: ctx}
}

// WithTenantExec executes a statement with RLS enforcement in a short
// transaction. Returns the command tag and commits on success.
func WithTenantExec(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) (pgconn.CommandTag, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return pool.Exec(ctx, sql, args...)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, fmt.Errorf("rls: begin tx: %w", err)
	}

	if err := setTenantOnTx(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return pgconn.CommandTag{}, err
	}

	ct, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx)) // (#32) detached cleanup
		return pgconn.CommandTag{}, err
	}

	if err := tx.Commit(context.WithoutCancel(ctx)); err != nil { // (#32) finalize must survive caller cancel
		return pgconn.CommandTag{}, fmt.Errorf("rls: commit: %w", err)
	}

	return ct, nil
}

// ResetSessionVar resets app.tenant_id to empty on a pooled connection. This is
// called by pgxpool AfterRelease hooks to prevent tenant context leakage
// between pooled connections.
func ResetSessionVar(ctx context.Context, conn *pgxpool.Conn) error {
	_, err := conn.Exec(ctx, fmt.Sprintf("SET %s = ''", tenantSessionVar))
	return err
}

// InitSessionVar sets app.tenant_id to empty on a fresh connection. Called
// by pgxpool AfterConnect hooks to ensure a clean starting state.
func InitSessionVar(ctx context.Context, conn *pgxpool.Conn) error {
	_, err := conn.Exec(ctx, fmt.Sprintf("SET %s = ''", tenantSessionVar))
	return err
}

// setTenantOnTx extracts the tenant from context and sets app.tenant_id
// on the transaction using set_config(..., true) which is equivalent to
// SET LOCAL - scoped to the transaction.
func setTenantOnTx(ctx context.Context, tx pgx.Tx) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		// No tenant in context - RLS policies will see empty app.tenant_id.
		// This is correct for system-level operations.
		return nil
	}
	if tc.TenantID == uuid.Nil {
		return nil
	}

	_, err = tx.Exec(ctx,
		"SELECT set_config($1, $2, true)",
		tenantSessionVar, tc.TenantID.String(),
	)
	if err != nil {
		return fmt.Errorf("rls: set tenant context: %w", err)
	}
	return nil
}

// txOptions extracts the first pgx.TxOptions from variadic args, or returns default.
func txOptions(opts []pgx.TxOptions) pgx.TxOptions {
	if len(opts) > 0 {
		return opts[0]
	}
	return pgx.TxOptions{}
}

// --- Internal wrappers ---

// rlsRows wraps pgx.Rows so that Close() also ends the wrapping transaction.
type rlsRows struct {
	pgx.Rows
	tx  pgx.Tx
	ctx context.Context
}

func (r *rlsRows) Close() {
	r.Rows.Close()
	// Best-effort commit - the query is done, just clean up the tx.
	// (#32) Detached ctx: a client disconnect between query completion and
	// Close would cancel the commit and strand the connection in the pool
	// idle-in-transaction.
	_ = r.tx.Commit(context.WithoutCancel(r.ctx))
}

// rlsRow wraps pgx.Row so that Scan also ends the wrapping transaction.
type rlsRow struct {
	pgx.Row
	tx  pgx.Tx
	ctx context.Context
}

func (r *rlsRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	_ = r.tx.Rollback(context.WithoutCancel(r.ctx)) // Read-only, rollback is safe; (#32) detached ctx
	return err
}

// errorRow implements pgx.Row and always returns the given error on Scan.
type errorRow struct {
	err error
}

func (e errorRow) Scan(dest ...any) error { return e.err }
