package service

// (#223 R89) regression: the password-grant MFA COUNT must FAIL CLOSED on
// DB errors unless GGID_ENV is explicitly test/dev. The old predicate
// (env != "" && env != test && dev) left every deployment with GGID_ENV
// unset - the factory default - silently skipping MFA on any DB error.

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// mfaErrPool delegates to fakePool but answers the mfa_devices COUNT with
// an infra error (simulated DB outage on exactly the MFA check).
type mfaErrPool struct {
	fakePool
}

func (p *mfaErrPool) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM mfa_devices") {
		return fakeRow{scanFn: func(dest ...any) error {
			return stderrors.New("connection refused (simulated mfa outage)")
		}}
	}
	return p.fakePool.QueryRow(context.Background(), sql, args...)
}

func (p *mfaErrPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.fakePool.Query(ctx, sql, args...)
}

func (p *mfaErrPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.fakePool.Exec(ctx, sql, args...)
}

func TestPasswordGrant_MFACountErrorFailsClosed(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, _ := crypto.HashPassword("correct-pass-123")
	svc.SetPool(&mfaErrPool{fakePool{userID: uuid.New(), credHash: hash}})

	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	grant := func() error {
		_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
			TenantID: testTenantID,
			Username: "admin",
			Password: "correct-pass-123",
			ClientID: "ggid-console",
			Scope:    []string{"openid"},
		})
		return err
	}

	// Production default (env explicitly production): must fail closed.
	t.Setenv("GGID_ENV", "production")
	if err := grant(); err == nil || !strings.Contains(err.Error(), "MFA check failed") {
		t.Fatalf("#223 production env: want fail-closed 'MFA check failed', got %v", err)
	}

	// Factory default (env unset) is also production: must fail closed.
	t.Setenv("GGID_ENV", "")
	if err := grant(); err == nil || !strings.Contains(err.Error(), "MFA check failed") {
		t.Fatalf("#223 unset env (factory default): want fail-closed 'MFA check failed', got %v", err)
	}

	// Explicit test env keeps the fail-open carve-out for local setup.
	t.Setenv("GGID_ENV", "test")
	if err := grant(); err != nil && strings.Contains(err.Error(), "MFA check failed") {
		t.Fatalf("#223 test env: the mfa COUNT error must not be the failure reason, got %v", err)
	}
}
