package service

// (#336 R147) regression: the family revocation sweep is a point-in-time
// UPDATE over existing rows - a session logout firing between the consume
// step and the rotated-token INSERT cannot see N+1, leaving a zombie live
// refresh token in a revoked family for 30 days. The post-insert guard
// re-checks session revoked_at AFTER the insert and kills N+1. Simulate
// the race: the sessions QueryRow returns NULL (pre-check passes) the
// first time and a revoked timestamp (logout landed mid-grant) the second
// time - the grant must abort AND the family sweep must fire again so the
// just-inserted N+1 is revoked.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// lateLogoutPool: the sessions row looks live on the first read, revoked
// on the second (logout racing the rotation).
type lateLogoutPool struct {
	fakePool
	sessionsReads int
}

func (p *lateLogoutPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "SELECT status FROM users") {
		return fakeRow{scanFn: func(dest ...any) error {
			if sp, ok := dest[0].(*string); ok {
				*sp = "active"
			}
			return nil
		}}
	}
	if strings.Contains(sql, "revoked_at FROM sessions") {
		p.sessionsReads++
		n := p.sessionsReads
		return fakeRow{scanFn: func(dest ...any) error {
			if n == 1 {
				return pgx.ErrNoRows // session live at grant start
			}
			// Logout landed mid-grant.
			now := time.Now()
			if d, ok := dest[0].(**time.Time); ok {
				*d = &now
			}
			return nil
		}}
	}
	return p.fakePool.QueryRow(context.Background(), sql)
}

func TestRefreshToken_FamilyRevokeRaceKillsRotatedToken(t *testing.T) {
	clientRepo := newMockClientRepo()
	tokenRepo := &familyAwareTokenRepo{}
	svc := NewOAuthService(clientRepo, newMockCodeRepo(), tokenRepo, newMockKeyProvider(), "https://test.ggid.dev")
	pool := &lateLogoutPool{}
	svc.SetPool(pool)

	client := addRefreshClient(t, clientRepo, "gcid_v1_336")
	_ = tokenRepo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: testTenantID, ClientID: client.ID, UserID: uuid.New(),
		TokenHash: hashTokenSHA256("v1-336-token"), ExpiresAt: time.Now().Add(24 * time.Hour),
		FamilyID: "fam-336", SessionID: uuid.New(),
	})

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID: testTenantID, RefreshToken: "v1-336-token", ClientID: "gcid_v1_336",
	})
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("#336: expected revoked-family abort, got resp=%v err=%v", resp, err)
	}
	if resp != nil {
		t.Fatal("#336: response must be nil when the family was revoked mid-grant")
	}
	// The post-insert guard must have fired a second family sweep that
	// revokes the freshly inserted N+1 (first sweep is from... none: the
	// grant itself never called revokeFamily pre-insert here, so >=1 call
	// means the guard ran and swept the new token).
	if len(tokenRepo.familyRevoked) == 0 {
		t.Fatal("#336: post-insert guard did not fire a family sweep to kill N+1")
	}
	for _, rt := range tokenRepo.refreshTokens {
		if rt.FamilyID == "fam-336" && !rt.Revoked {
			t.Fatal("#336: zombie rotated token survived in the revoked family")
		}
	}
}
