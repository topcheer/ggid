package service

import (
	"context"
	"strings"
	"testing"

	stderrors "errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// mirrorPool captures every Exec/QueryRow against the pool and answers each
// with the next queued result. Used to assert the #29 Option-B revocation
// mirror: the SECURITY DEFINER function is attempted first (QueryRow, R44:
// the fn's revoked-row count is now scanned), and a failure falls back to
// the corrected raw UPDATE (revoked_at form).
type mirrorPool struct {
	calls    []string
	results  []error // consumed by Exec
	scanInts []int   // successful QueryRow scan values (fn revoked-count)
	execTag  string  // CommandTag returned by Exec (default "UPDATE 1")
}

func (p *mirrorPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	p.calls = append(p.calls, strings.TrimSpace(sql))
	if len(p.scanInts) > 0 {
		v := p.scanInts[0]
		p.scanInts = p.scanInts[1:]
		return fakeRow{scanFn: func(dest ...any) error {
			if d, ok := dest[0].(*int); ok {
				*d = v
			}
			return nil
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}
func (p *mirrorPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &emptyRows{}, nil
}
func (p *mirrorPool) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	p.calls = append(p.calls, strings.TrimSpace(sql))
	tag := p.execTag
	if tag == "" {
		tag = "UPDATE 1"
	}
	if len(p.results) == 0 {
		return pgconn.NewCommandTag(tag), nil
	}
	err := p.results[0]
	p.results = p.results[1:]
	return pgconn.NewCommandTag(tag), err
}

// (#29 Option-B) The auth-store revocation mirror must route through the
// tenant-blind SECURITY DEFINER function (migration 058) because
// refresh_tokens is RLS-FORCED and /revoke has no tenant context.
func TestRevokeToken_MirrorUsesSecurityDefinerFn(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	pool := &mirrorPool{scanInts: []int{1}} // fn revokes 1 row -> durable
	svc.SetPool(pool)

	// Opaque token (no dot) takes the refresh-token branch; no rdb wired so
	// the pool mirror is the only DB effect.
	if err := svc.RevokeToken("opaque-refresh-token-value"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if len(pool.calls) == 0 {
		t.Fatal("expected at least one pool call (revocation mirror)")
	}
	first := pool.calls[0]
	if !strings.Contains(first, "revoke_auth_refresh_by_hash") {
		t.Fatalf("first mirror statement should call the SECURITY DEFINER fn, got: %s", first)
	}
	if len(pool.calls) != 1 {
		t.Fatalf("fn success (1 row) must not fall through to the raw fallback, got %d calls: %v", len(pool.calls), pool.calls)
	}
}

// Pre-058 environments (fn missing) fall back to the CORRECTED raw UPDATE:
// revoked_at form. The historical statement referenced a nonexistent
// "revoked" boolean column - auth refresh_tokens only has revoked_at.
func TestRevokeToken_MirrorFallbackCorrectedSQL(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	pool := &mirrorPool{results: []error{nil}} // fn scan errors -> fallback Exec succeeds (1 row)
	svc.SetPool(pool)

	if err := svc.RevokeToken("opaque-refresh-token-value"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if len(pool.calls) < 2 {
		t.Fatalf("expected fn attempt + raw fallback, got %d calls: %v", len(pool.calls), pool.calls)
	}
	fallback := pool.calls[1]
	if !strings.Contains(fallback, "SET revoked_at = NOW()") {
		t.Fatalf("fallback must use the revoked_at form, got: %s", fallback)
	}
	if strings.Contains(fallback, "revoked = false") || strings.Contains(fallback, "SET revoked = true") {
		t.Fatalf("fallback must not reference the nonexistent revoked boolean column: %s", fallback)
	}
}

// (#29 R44 honesty) The fn reporting 0 revoked rows (already revoked or
// unknown hash) must NOT claim durable success - and must NOT run the raw
// fallback (the fn exists). With no other durable tier wired, RevokeToken
// fails closed instead of the historical lying 200.
func TestRevokeToken_MirrorFnZeroRowsFailsClosed(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	svc.tokenRepo = &failingRefreshRepo{&mockTokenRepo{}} // pool mirror is the only arbiter
	pool := &mirrorPool{scanInts: []int{0}}
	svc.SetPool(pool)

	if err := svc.RevokeToken("opaque-refresh-token-value"); err == nil {
		t.Fatal("fn revoking 0 rows must fail closed, got nil error")
	}
	if len(pool.calls) != 1 || !strings.Contains(pool.calls[0], "revoke_auth_refresh_by_hash") {
		t.Fatalf("0-row fn result must not trigger the raw fallback, got calls: %v", pool.calls)
	}
}

// (#29 R44 honesty) The pre-058 raw fallback matching 0 rows (empty
// app.tenant_id under RLS-FORCED refresh_tokens, or an already-revoked
// token) must not claim durable success either.
func TestRevokeToken_MirrorFallbackZeroRowsFailsClosed(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	svc.tokenRepo = &failingRefreshRepo{&mockTokenRepo{}} // pool mirror is the only arbiter
	pool := &mirrorPool{execTag: "UPDATE 0"}              // fn scan errors -> fallback matches 0 rows
	svc.SetPool(pool)

	if err := svc.RevokeToken("opaque-refresh-token-value"); err == nil {
		t.Fatal("0-row fallback must fail closed, got nil error")
	}
}
