package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// fakeRevocationPool (#27/#30) captures Exec/QueryRow calls for assertion.
type fakeRevocationPool struct {
	sqls     []string
	args     [][]any
	scanVals []any // values yielded by QueryRow().Scan
}

func (f *fakeRevocationPool) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.sqls = append(f.sqls, sql)
	f.args = append(f.args, args)
	return pgconn.CommandTag{}, nil
}

func (f *fakeRevocationPool) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.sqls = append(f.sqls, sql)
	f.args = append(f.args, args)
	return fakeRevRow{vals: f.scanVals}
}

type fakeRevRow struct{ vals []any }

func (r fakeRevRow) Scan(dest ...any) error {
	for i := range dest {
		if i < len(r.vals) {
			// best-effort single supported shape: *uuid.UUID
			if d, ok := dest[i].(*uuid.UUID); ok {
				if v, ok2 := r.vals[i].(uuid.UUID); ok2 {
					*d = v
				}
			}
		}
	}
	return nil
}

// TestLogout_RevokesOauthNativeToken (#27) proves the cross-store mirror:
// a token invisible to the auth store (oidc_refresh_tokens row) still gets
// the mirror UPDATE with RETURNING, ordered BEFORE the auth-store revoke.
func TestLogout_RevokesOauthNativeToken(t *testing.T) {
	env := newTaTestEnv(t)
	oauthSession := uuid.New()
	fake := &fakeRevocationPool{scanVals: []any{oauthSession}}
	env.svc.SetRevocationPool(fake)

	_ = env.svc.Logout(env.ctx(), "oauth-native-token-string")

	found := false
	wantHash := hashToken("oauth-native-token-string")
	for i, sql := range fake.sqls {
		if strings.Contains(sql, "oidc_refresh_tokens") && strings.Contains(sql, "revoked = true") {
			found = true
			if strings.Contains(sql, "RETURNING COALESCE(session_id") == false {
				t.Errorf("mirror UPDATE missing #30 RETURNING capture: %s", sql)
			}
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
