package service

import (
	"context"
	"strings"
	"testing"

	stderrors "errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// mirrorPool captures every Exec against the pool and answers each with the
// next queued result. Used to assert the #29 Option-B revocation mirror:
// the SECURITY DEFINER function is attempted first, and a failure falls
// back to the corrected raw UPDATE (revoked_at form).
type mirrorPool struct {
	calls    []string
	results  []error
	readonly bool
}

func (p *mirrorPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	_ = sql
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}
func (p *mirrorPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, stderrors.New("not implemented")
}
func (p *mirrorPool) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	p.calls = append(p.calls, strings.TrimSpace(sql))
	if len(p.results) == 0 {
		return pgconn.NewCommandTag(""), nil
	}
	err := p.results[0]
	p.results = p.results[1:]
	return pgconn.NewCommandTag(""), err
}

// (#29 Option-B) The auth-store revocation mirror must route through the
// tenant-blind SECURITY DEFINER function (migration 058) because
// refresh_tokens is RLS-FORCED and /revoke has no tenant context.
func TestRevokeToken_MirrorUsesSecurityDefinerFn(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	pool := &mirrorPool{}
	svc.SetPool(pool)

	// Opaque token (no dot) takes the refresh-token branch; no rdb wired so
	// the pool mirror is the only DB effect.
	if err := svc.RevokeToken("opaque-refresh-token-value"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if len(pool.calls) == 0 {
		t.Fatal("expected at least one pool Exec (revocation mirror)")
	}
	first := pool.calls[0]
	if !strings.Contains(first, "revoke_auth_refresh_by_hash") {
		t.Fatalf("first mirror statement should call the SECURITY DEFINER fn, got: %s", first)
	}
}

// Pre-058 environments (fn missing) fall back to the CORRECTED raw UPDATE:
// revoked_at form. The historical statement referenced a nonexistent
// "revoked" boolean column - auth refresh_tokens only has revoked_at.
func TestRevokeToken_MirrorFallbackCorrectedSQL(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	pool := &mirrorPool{results: []error{
		stderrors.New(`function revoke_auth_refresh_by_hash(unknown) does not exist`),
		nil,
	}}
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
