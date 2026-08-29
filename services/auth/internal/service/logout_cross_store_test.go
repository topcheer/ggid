package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// fakeRevocationPool (#27) captures Exec calls for assertion.
type fakeRevocationPool struct {
	sqls []string
	args [][]any
}

func (f *fakeRevocationPool) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.sqls = append(f.sqls, sql)
	f.args = append(f.args, args)
	return pgconn.CommandTag{}, nil
}

// TestLogout_RevokesOauthNativeToken (#27) proves the cross-store mirror:
// a token invisible to the auth store (oidc_refresh_tokens row) still gets
// the mirror UPDATE when a revocation pool is wired. Unknown-token path is
// the faithful stand-in: FindRefreshTokenByHash misses either way.
func TestLogout_RevokesOauthNativeToken(t *testing.T) {
	env := newTaTestEnv(t)
	fake := &fakeRevocationPool{}
	env.svc.SetRevocationPool(fake)

	_ = env.svc.Logout(env.ctx(), "oauth-native-token-string")

	if len(fake.sqls) == 0 {
		t.Fatal("cross-store mirror UPDATE not executed")
	}
	found := false
	wantHash := hashToken("oauth-native-token-string")
	for i, sql := range fake.sqls {
		if strings.Contains(sql, "oidc_refresh_tokens") && strings.Contains(sql, "revoked = true") {
			found = true
			if got := fake.args[i][0]; got != wantHash {
				t.Errorf("mirror UPDATE hash = %v, want %v", got, wantHash)
			}
			if strings.Contains(sql, "WHERE token_hash = $1 AND revoked = false") == false {
				t.Errorf("mirror UPDATE missing revoked = false guard: %s", sql)
			}
		}
	}
	if !found {
		t.Errorf("no oidc_refresh_tokens UPDATE captured, got: %v", fake.sqls)
	}
}

// TestLogout_NilRevocationPoolDegraded: unwired pool must keep Logout
// working auth-store-only (documented previous behavior). Mirror of the
// pre-existing TestLogout_UnknownToken tolerance: unknown tokens may
// surface a not-found error from the auth store - the contract under test
// is "no panic, no cross-store dependency".
func TestLogout_NilRevocationPoolDegraded(t *testing.T) {
	env := newTaTestEnv(t)
	_ = env.svc.Logout(env.ctx(), "nonexistent-token") // must not panic
}
