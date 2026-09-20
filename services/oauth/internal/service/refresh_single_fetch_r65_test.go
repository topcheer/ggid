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

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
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

// TestExchangeAuthorizationCode_SingleUserRolesFetch_R65 pins the OTHER
// leg of the prefetchedRoles contract: the authorization_code exchange
// passes nil (its :87 role-keys fetch belongs to code CREATION, a different
// request), so WithAMR must run its internal fetch exactly once - not
// zero (roles claim must not vanish) and not twice.
func TestExchangeAuthorizationCode_SingleUserRolesFetch_R65(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	userID := uuid.New()
	secretHash, _ := ggidcrypto.HashPassword("r65-exchange-secret")
	clientRepo.clients["r65_ex_client"] = &domain.OAuthClient{
		ID:               uuid.New(),
		TenantID:         testTenantID,
		ClientID:         "r65_ex_client",
		ClientSecretHash: secretHash,
		Type:             domain.ClientTypeConfidential,
		RedirectURIs:     []string{"https://app.example.com/callback"},
		Enabled:          true,
	}

	plainCode, err := svc.CreateAuthorizationCode(context.Background(), &AuthorizeRequest{
		TenantID:     testTenantID,
		ClientID:     "r65_ex_client",
		RedirectURI:  "https://app.example.com/callback",
		ResponseType: "code",
		State:        "s",
		Scope:        []string{"openid", "profile"},
		Nonce:        "n",
		UserID:       userID,
	})
	if err != nil {
		t.Fatalf("CreateAuthorizationCode: %v", err)
	}

	// Wire the counting pool only AFTER code creation so the count isolates
	// the exchange mint (creation's :87 role-keys fetch is a different request).
	pool := &r65CountingPool{}
	svc.SetPool(pool)

	resp, err := svc.ExchangeAuthorizationCode(context.Background(), &TokenExchangeRequest{
		TenantID:     testTenantID,
		GrantType:    "authorization_code",
		Code:         plainCode,
		RedirectURI:  "https://app.example.com/callback",
		ClientID:     "r65_ex_client",
		ClientSecret: "r65-exchange-secret",
	})
	if err != nil {
		t.Fatalf("ExchangeAuthorizationCode: %v", err)
	}
	if resp.AccessToken == "" {
		t.Fatal("expected non-empty access_token")
	}
	if n := pool.userRolesJoinCount(); n != 1 {
		t.Fatalf("user_roles join ran %d times per exchange mint, want exactly 1 (nil-prefetch internal fetch; queries: %v)", n, pool.queries)
	}
}
