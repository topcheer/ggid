package service

// (#216 R86) regression: the authoritative DB tier of IsTokenRevoked must
// fail CLOSED - SELECT EXISTS always returns one row, so any scan error is
// an infrastructure failure, and returning false (the pre-fix fall-through)
// let a revoked token introspect active:true / serve /userinfo claims
// during DB blips, contradicting the fail-safe-deny ladder.

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// revokedScanErrPool answers the DB-tier scan with an infra error.
type revokedScanErrPool struct{}

func (p *revokedScanErrPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error {
		return stderrors.New("connection refused (simulated)")
	}}
}
func (p *revokedScanErrPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}
func (p *revokedScanErrPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, stderrors.New("not implemented")
}

func TestIsTokenRevoked_DBErrorFailsClosed(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()

	// Valid signed token so ParseAccessToken succeeds and the DB tier runs.
	token, _, err := svc.issueAccessToken(context.Background(), uuid.New(), testTenantID, "test-client", "openid")
	if err != nil {
		t.Fatalf("issueAccessToken: %v", err)
	}

	svc.SetPool(&revokedScanErrPool{})

	if !svc.IsTokenRevoked(token) {
		t.Fatal("#216: DB-tier scan error must fail closed (revoked=true), got false")
	}
}
