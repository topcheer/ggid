package service

// (#212/#213 R83) regressions: the refresh-grant security bookkeeping on the
// sessions table must fail closed - an unreadable revocation check must not
// mint a fresh 30-day pair, and a failed JTI write-back must not hand out an
// access token Logout can never blocklist.

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// sessionsInfraPool fails every sessions-table read with an infra error.
type sessionsInfraPool struct{}

func (p *sessionsInfraPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error {
		return stderrors.New("connection refused (simulated)")
	}}
}
func (p *sessionsInfraPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, stderrors.New("not implemented")
}
func (p *sessionsInfraPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

// jtiFailPool lets the revocation check pass (ErrNoRows, the legitimate
// legacy-orphan case), returns an active user, and fails only the JTI Exec.
type jtiFailPool struct{ execErrs int }

func (p *jtiFailPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM sessions"):
		return fakeRow{scanFn: func(dest ...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "FROM users"):
		return fakeRow{scanFn: func(dest ...any) error {
			if sp, ok := dest[0].(*string); ok {
				*sp = "active"
			}
			return nil
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}
func (p *jtiFailPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, stderrors.New("not implemented")
}
func (p *jtiFailPool) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "UPDATE sessions SET jti") {
		p.execErrs++
		return pgconn.NewCommandTag(""), stderrors.New("jti write failed (simulated)")
	}
	return pgconn.NewCommandTag(""), nil
}

func TestRefreshToken_RevocationCheckFailsClosed(t *testing.T) {
	clientRepo := newMockClientRepo()
	tokenRepo := &familyAwareTokenRepo{}
	svc := NewOAuthService(clientRepo, newMockCodeRepo(), tokenRepo, newMockKeyProvider(), "https://test.ggid.dev")
	svc.SetPool(&sessionsInfraPool{})

	client := addRefreshClient(t, clientRepo, "gcid_v1_212")
	_ = tokenRepo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: testTenantID, ClientID: client.ID, UserID: uuid.New(),
		TokenHash: hashTokenSHA256("v1-212-token"), ExpiresAt: time.Now().Add(24 * time.Hour),
		SessionID: uuid.New(), // non-Nil: the revocation check runs
	})

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID: testTenantID, RefreshToken: "v1-212-token", ClientID: "gcid_v1_212",
	})
	if err == nil || !strings.Contains(err.Error(), "revocation check unavailable") {
		t.Fatalf("#212: expected fail-closed revocation-check error, got resp=%v err=%v", resp, err)
	}
	if resp != nil {
		t.Fatal("#212: response must be nil when the revocation check is unavailable")
	}
}

func TestRefreshToken_JTIWriteBackFailureAbortsGrant(t *testing.T) {
	clientRepo := newMockClientRepo()
	tokenRepo := &familyAwareTokenRepo{}
	svc := NewOAuthService(clientRepo, newMockCodeRepo(), tokenRepo, newMockKeyProvider(), "https://test.ggid.dev")
	pool := &jtiFailPool{}
	svc.SetPool(pool)

	client := addRefreshClient(t, clientRepo, "gcid_v3_213")
	_ = tokenRepo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: testTenantID, ClientID: client.ID, UserID: uuid.New(),
		TokenHash: hashTokenSHA256("v3-213-token"), ExpiresAt: time.Now().Add(24 * time.Hour),
		SessionID: uuid.New(),
	})

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID: testTenantID, RefreshToken: "v3-213-token", ClientID: "gcid_v3_213",
	})
	if err == nil || !strings.Contains(err.Error(), "jti update failed") {
		t.Fatalf("#213: expected JTI-update abort error, got resp=%v err=%v", resp, err)
	}
	if resp != nil {
		t.Fatal("#213: no tokens may be handed out when the JTI write-back fails")
	}
	if pool.execErrs == 0 {
		t.Fatal("#213: test did not exercise the JTI failure path")
	}
}
