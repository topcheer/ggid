package service

// (#335 R147) regression: fetchUserRoleKeys/fetchUserRoles previously
// swallowed DB errors and returned nil - all grant paths then minted
// tokens with zero role-derived scopes while returning success (real
// admins silently de-privileged, no log). The fix propagates the error;
// CreateAuthorizationCode must fail-closed instead of minting.

import (
	"context"
	"errors"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// errDBPool is a PoolQuerier whose every Query fails (DB-down shape).
type errDBPool struct{}

func (errDBPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { return nil }
func (errDBPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("db down")
}
func (errDBPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestFetchUserRoleKeys_DBErrorFailsClosed(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	secretHash, _ := crypto.HashPassword("s")
	client := &domain.OAuthClient{
		ID:               uuid.New(),
		TenantID:         testTenantID,
		ClientID:         "fail-closed-client",
		ClientSecretHash: secretHash,
		Type:             domain.ClientTypeConfidential,
		RedirectURIs:     []string{"https://a.example.com/cb"},
		Scopes:           []string{"openid"},
		Enabled:          true,
	}
	clientRepo.clients["fail-closed-client"] = client

	// Inject a DB that errors on every role query.
	svc.pool = errDBPool{}

	_, err := svc.CreateAuthorizationCode(context.Background(), &AuthorizeRequest{
		TenantID:     testTenantID,
		ClientID:     "fail-closed-client",
		RedirectURI:  "https://a.example.com/cb",
		ResponseType: "code",
		State:        "test-state",
		Scope:        []string{"openid"},
		UserID:       uuid.New(),
	})
	if err == nil {
		t.Fatal("expected fail-closed error when role-key query fails (previously minted a token with zero role scopes and returned success)")
	}
}
