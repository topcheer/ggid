package service

// (#227 R90) regression: evaluateConditionalAccess must filter on the REAL
// tenant_id UUID column (idx_cond_access_tenant, migration 026) - the old
// data->>'tenant_id' JSONB predicate could not use the index, seq-scanning
// the shared policy table on every password login.

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// capSQLPool records the last Query SQL and returns no rows.
type capSQLPool struct {
	mu  sync.Mutex
	sql string
}

func (p *capSQLPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error { return errFakeNoRows }}
}
func (p *capSQLPool) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	p.mu.Lock()
	p.sql = sql
	p.mu.Unlock()
	return &emptyRows{}, nil
}
func (p *capSQLPool) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

type emptyRows struct{}

func (r *emptyRows) Next() bool                                   { return false }
func (r *emptyRows) Err() error                                   { return nil }
func (r *emptyRows) Close()                                       {}
func (r *emptyRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *emptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *emptyRows) Scan(...any) error                            { return errFakeNoRows }
func (r *emptyRows) Values() ([]any, error)                       { return nil, nil }
func (r *emptyRows) RawValues() [][]byte                          { return nil }
func (r *emptyRows) Conn() *pgx.Conn                              { return nil }

var errFakeNoRows = &notFoundErrStub{}

type notFoundErrStub struct{}

func (e *notFoundErrStub) Error() string { return "no rows in result set" }

func TestConditionalAccess_SQLUsesTenantColumn(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	pool := &capSQLPool{}
	svc.SetPool(pool)

	svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "user")

	pool.mu.Lock()
	sql := pool.sql
	pool.mu.Unlock()
	if sql == "" {
		t.Fatal("#227: conditional-access query did not reach the pool")
	}
	if !strings.Contains(sql, "WHERE tenant_id = $1::uuid") {
		t.Fatalf("#227: query must filter on the indexed tenant_id column, got: %s", sql)
	}
	if strings.Contains(sql, "data->>'tenant_id'") {
		t.Fatalf("#227: JSONB tenant predicate must be gone, got: %s", sql)
	}
}
