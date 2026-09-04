package rbac

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PgxPool implements PoolExecutor using *pgxpool.Pool.
type PgxPool struct {
	Pool *pgxpool.Pool
}

func (p *PgxPool) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	tag, err := p.Pool.Exec(ctx, sql, args...)
	return &pgxTag{tag}, err
}

type pgxTag struct {
	tag pgconn.CommandTag
}

func (t *pgxTag) RowsAffected() int64 {
	return t.tag.RowsAffected()
}

// NewPgxPool wraps a pgxpool.Pool for EnsureSystemPermissions.
func NewPgxPool(pool *pgxpool.Pool) *PgxPool {
	return &PgxPool{Pool: pool}
}

// PgxConn implements PoolExecutor using *pgx.Conn (single-connection
// bootstrap paths that pgx.Connect rather than a pool).
type PgxConn struct {
	Conn *pgx.Conn
}

func (c *PgxConn) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	tag, err := c.Conn.Exec(ctx, sql, args...)
	return &pgxTag{tag}, err
}

// NewPgxConn wraps a *pgx.Conn for EnsureSystemPermissions.
func NewPgxConn(conn *pgx.Conn) *PgxConn {
	return &PgxConn{Conn: conn}
}

// PgxTx implements PoolExecutor using pgx.Tx (transactional bootstrap paths).
type PgxTx struct {
	Tx pgx.Tx
}

func (t *PgxTx) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	tag, err := t.Tx.Exec(ctx, sql, args...)
	return &pgxTag{tag}, err
}

// NewPgxTx wraps a pgx.Tx for EnsureSystemPermissions.
func NewPgxTx(tx pgx.Tx) *PgxTx {
	return &PgxTx{Tx: tx}
}
