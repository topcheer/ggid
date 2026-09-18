package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newTestOAuthServiceForRevocation() *OAuthService {
	return &OAuthService{}
}

func TestTokenRevocation_EmptyToken(t *testing.T) {
	svc := newTestOAuthServiceForRevocation()
	// RFC 7009: empty token should return nil (always 200)
	err := svc.RevokeToken("")
	if err != nil {
		t.Errorf("RevokeToken('') should be nil, got %v", err)
	}
}

func TestTokenRevocation_NotRevoked(t *testing.T) {
	svc := newTestOAuthServiceForRevocation()
	// A random token that was never revoked — IsTokenRevoked should return false.
	tokenStr := "test-token-" + uuid.New().String()
	if svc.IsTokenRevoked(tokenStr) {
		t.Error("unknown token should not be revoked")
	}
}

func TestTokenRevocation_ExpiredRevocation(t *testing.T) {
	svc := newTestOAuthServiceForRevocation()
	tokenStr := "expired-revocation-" + uuid.New().String()
	tokenHash := hashTokenSHA256(tokenStr)
	revokedTokens.Store(tokenHash, int64(time.Now().Add(-1*time.Hour).Unix()))

	// IsTokenRevoked checks the in-memory map without expiry validation.
	// Expired entries are cleaned up by the reaper goroutine, not IsTokenRevoked.
	// So an expired entry will still be reported as revoked until reaped.
	if !svc.IsTokenRevoked(tokenStr) {
		t.Error("in-memory revokedTokens map does not check expiry — expired entry still counts as revoked until reaped")
	}

	// Clean up
	revokedTokens.Delete(tokenHash)
}

func TestTokenRevocation_ActiveRevocation(t *testing.T) {
	svc := newTestOAuthServiceForRevocation()
	// Directly store a valid revocation entry in the blacklist.
	tokenStr := "active-revocation-" + uuid.New().String()
	tokenHash := hashTokenSHA256(tokenStr)
	revokedTokens.Store(tokenHash, int64(time.Now().Add(1*time.Hour).Unix()))

	// IsTokenRevoked should return true.
	if !svc.IsTokenRevoked(tokenStr) {
		t.Error("actively revoked token should be reported as revoked")
	}
}

// failingRefreshRepo forces the refresh-revoke write to fail (durable-tier
// outage injection for the #770 tests).
type failingRefreshRepo struct{ *mockTokenRepo }

func (f *failingRefreshRepo) RevokeRefreshToken(_ context.Context, _ uuid.UUID, _ string) error {
	return &simpleErr{"refresh revoke failed (simulated outage)"}
}

// (#770 R500 sa-107) RevokeToken used to swallow every durable-tier
// failure and return nil, which made the /revoke handler's new 503 branch
// unreachable. With Redis configured but failing on every write (and no
// DB tier configured), the JWT path must now surface an error - the
// sync.Map fallback only covers the local pod.
func TestSec_RevokeToken_DurableTierAllFailed_Errors(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	seedJWTBearerClient(t, clientRepo)
	svc.SetRedisClient(&failSetRdb{})

	userID := uuid.New()
	token, _, err := svc.issueAccessToken(context.Background(), userID, testTenantID, "test-client", "openid profile")
	if err != nil {
		t.Fatalf("issueAccessToken: %v", err)
	}
	if err := svc.RevokeToken(token); err == nil {
		t.Fatal("RevokeToken must error when every configured durable tier fails (Redis down, no DB)")
	}
	// The same-pod stopgap still makes IsTokenRevoked true locally.
	if !svc.IsTokenRevoked(token) {
		t.Error("in-memory stopgap should still mark the token revoked on this pod")
	}
}

// Mirror of the above for the refresh-token branch: tokenRepo failing AND
// rdb-only config with a failing Set must surface the error (a succeeding
// mock repo legitimately counts as durable and must NOT error).
func TestSec_RevokeToken_RefreshAllTiersFailed_Errors(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	svc.SetRedisClient(&failSetRdb{})
	svc.tokenRepo = &failingRefreshRepo{&mockTokenRepo{}}
	// Refresh tokens carry no "." (opaque), so the refresh branch runs.
	if err := svc.RevokeToken("opaquerefreshtoken123"); err == nil {
		t.Fatal("refresh-path RevokeToken must error when every configured durable tier fails")
	}
}
