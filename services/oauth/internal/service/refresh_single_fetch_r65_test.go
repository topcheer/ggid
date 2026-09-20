package service

// (R65) pins the refresh-grant single-fetch fix: issueAccessTokenWithAMR
// used to refetch the user_roles/roles join that grant_refresh had ALREADY
// fetched for the scope string's role keys - two identical queries per
// refresh mint. The prefetchedRoles pass-through reuses the grant-layer
// result; the counting pool below asserts the user_roles join runs exactly
// ONCE per RefreshToken call (old shape: twice).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// r65CountingPool captures every Query SQL (fakeRow/emptyRows behavior
// follows the password_grant/r90 patterns: zero rows, benign Exec).
type r65CountingPool struct {
	queries []string
}

func (p *r65CountingPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "SELECT status FROM users") {
		return fakeRow{scanFn: func(dest ...any) error {
			if d, ok := dest[0].(*string); ok {
				*d = "active"
			}
			return nil
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return errFakeNoRows }}
}

func (p *r65CountingPool) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	p.queries = append(p.queries, strings.TrimSpace(sql))
	return &emptyRows{}, nil
}

func (p *r65CountingPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (p *r65CountingPool) userRolesJoinCount() int {
	n := 0
	for _, q := range p.queries {
		if strings.Contains(q, "FROM user_roles") {
			n++
		}
	}
	return n
}

func TestRefreshToken_SingleUserRolesFetch_R65(t *testing.T) {
	svc, _, _, tokenRepo := newTestOAuthService()

	result, err := svc.CreateClient(context.Background(), &CreateClientInput{
		TenantID:   testTenantID,
		Name:       "r65-single-fetch-client",
		Type:       domain.ClientTypeConfidential,
		GrantTypes: []string{"authorization_code", "refresh_token"},
	})
	if err != nil {
		t.Fatalf("CreateClient: %v", err)
	}

	pool := &r65CountingPool{}
	svc.SetPool(pool)

	userID := uuid.New()
	refreshToken := userID.String() + ".r65-refresh-secret"
	tokenRepo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  testTenantID,
		ClientID:  result.Client.ID,
		UserID:    userID,
		TokenHash: hashTokenSHA256(refreshToken),
		Scope:     []string{"openid", "profile"},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: refreshToken,
		ClientID:     result.Client.ClientID,
		ClientSecret: result.ClientSecret,
		Scope:        []string{"openid", "profile"},
	})
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if resp.AccessToken == "" {
		t.Fatal("expected non-empty access_token")
	}

	// The fix: exactly ONE user_roles/roles join per refresh mint. The old
	// shape ran the identical join twice (fetchUserRoleKeys for the scope
	// string + the internal WithAMR refetch for the roles claim).
	if n := pool.userRolesJoinCount(); n != 1 {
		t.Fatalf("user_roles join ran %d times per refresh, want exactly 1 (queries: %v)", n, pool.queries)
	}
}
