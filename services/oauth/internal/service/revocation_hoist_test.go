package service

import (
	"context"
	"strings"
	"testing"
	"time"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// failSetRdb satisfies RedisCmdable with a Set that ALWAYS fails - the R19
// #42 scenario (Redis blip exactly during RevokeToken).
type failSetRdb struct{}

var errFailSet = &simpleErr{"redis set failed (simulated outage)"}

type simpleErr struct{ msg string }

func (e *simpleErr) Error() string { return e.msg }

func (f *failSetRdb) Set(_ context.Context, _ string, _ any, _ time.Duration) error {
	return errFailSet
}
func (f *failSetRdb) SetNX(_ context.Context, _ string, _ any, _ time.Duration) (bool, error) {
	return false, nil
}
func (f *failSetRdb) Get(_ context.Context, _ string) (string, error) { return "", errFailSet }
func (f *failSetRdb) GetDel(_ context.Context, _ string) (string, error) {
	return "", errFailSet
}
func (f *failSetRdb) Del(_ context.Context, _ string) error { return nil }
func (f *failSetRdb) ZAdd(_ context.Context, _ string, _ float64, _ string) error {
	return nil
}

// (#42 R19) When Redis Set fails during RevokeToken, the DB-backed sessions
// revoke (UPDATE sessions SET revoked_at) must STILL run. Pre-fix it was
// nested inside the Set-success branch: a Redis blip left the sessions row
// unrevoked, and the 15s 'neg' marker cycle in IsTokenRevoked then masked
// the in-memory fallback indefinitely (revoked -> valid flip).
func TestRevokeToken_DBSessionRevokeRunsWhenRedisSetFails(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	// client_credentials client (bug_audit_test pattern).
	secret := generateClientSecret()
	hash, err := pkgcrypto.HashPassword(secret)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	client := &domain.OAuthClient{
		ID:               uuid.New(),
		TenantID:         testTenantID,
		ClientID:         "gcid_hoist_1",
		Name:             "Hoist Test",
		Type:             domain.ClientTypeConfidential,
		GrantTypes:       []string{"client_credentials"},
		Scopes:           []string{"openid"},
		Enabled:          true,
		ClientSecretHash: hash,
	}
	if err := clientRepo.CreateClient(context.Background(), client); err != nil {
		t.Fatalf("CreateClient: %v", err)
	}

	// Issue a real signed access token first (Redis untouched yet).
	resp, err := svc.ClientCredentials(context.Background(), &ClientCredentialsRequest{
		TenantID:     testTenantID,
		ClientID:     "gcid_hoist_1",
		ClientSecret: secret,
		Scope:        []string{"openid"},
	})
	if err != nil {
		t.Fatalf("ClientCredentials: %v", err)
	}

	// Now simulate the outage + capture pool statements.
	pool := &mirrorPool{}
	svc.SetPool(pool)
	svc.SetRedisClient(&failSetRdb{})

	if err := svc.RevokeToken(resp.AccessToken); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	for _, c := range pool.calls {
		if strings.Contains(c, "UPDATE sessions SET revoked_at") {
			return // PASS: DB tier revoked despite Redis failure
		}
	}
	t.Fatalf("sessions revoked_at UPDATE never ran with Redis Set failing; pool calls: %v", pool.calls)
}
