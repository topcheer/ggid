package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

// revGateRdb is the minimal RedisCmdable the revoke gate + RevokeToken touch.
// (Kept local: the service package's fakeRedisRdb is not exported.)
type revGateRdb struct {
	mu sync.Mutex
	kv map[string]string
}

func newRevGateRdb() *revGateRdb { return &revGateRdb{kv: map[string]string{}} }

func (f *revGateRdb) Set(_ context.Context, k string, v any, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kv[k] = revToString(v)
	return nil
}
func (f *revGateRdb) SetNX(_ context.Context, k string, v any, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.kv[k]; ok {
		return false, nil
	}
	f.kv[k] = revToString(v)
	return true, nil
}
func (f *revGateRdb) Get(_ context.Context, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kv[k], nil
}
func (f *revGateRdb) GetDel(_ context.Context, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.kv[k]
	delete(f.kv, k)
	return v, nil
}
func (f *revGateRdb) Del(_ context.Context, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kv, k)
	return nil
}
func (f *revGateRdb) ZAdd(_ context.Context, _ string, _ float64, _ string) error { return nil }

func revToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return ""
	}
}

func (f *revGateRdb) hasPrefix(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.kv {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// Pentest 2026-12-01 (S2 follow-up). Black-box observation from the public
// surface: with a password-grant (public) client, POST /oauth/revoke with
// token=<live refresh token> and no client_secret returned 401 invalid_client,
// and the refresh token still minted new access tokens afterwards. Root
// cause: the public-client gate only ran IntrospectToken (JWT-only), so an
// opaque refresh token never counted as proof of possession.
//
// Contract pinned here, per route (/oauth/revoke and /api/v1/oauth/revoke):
//   - live refresh token, no client creds  -> 200 and the token is revoked
//   - replay of the now-revoked token      -> 401 (not a liveness oracle)
//   - unknown / JWT-garbage / missing      -> 401
func TestPublicRevoke_AcceptsLiveRefreshToken(t *testing.T) {
	const live = "s2-live-refresh-token-opaque"

	for _, route := range []string{"/oauth/revoke", "/api/v1/oauth/revoke"} {
		t.Run(route, func(t *testing.T) {
			rdb := newRevGateRdb()
			svc := service.NewOAuthService(nil, nil, nil, nil, "test-issuer")
			svc.SetRedisClient(rdb)
			h := buildHandler(svc, nil, nil, nil, nil, nil)

			// What the Auth service's login path stores for a live RT:
			// key "ggid:rt:<sha256 hex>", value = token ID (UUID).
			sum := sha256.Sum256([]byte(live))
			rtKey := "ggid:rt:" + hex.EncodeToString(sum[:])
			if err := rdb.Set(context.Background(), rtKey, "22222222-2222-2222-2222-222222222222", time.Hour); err != nil {
				t.Fatal(err)
			}

			// 1. The logout call the SPA actually makes: token in the form
			//    body, no Authorization header, no client_secret.
			form := "token=" + url.QueryEscape(live) + "&token_type_hint=refresh_token"
			rec := revokeReq(t, h, route, form)
			if rec.Code != http.StatusOK {
				t.Fatalf("live refresh token: got %d, want 200 (body %s)", rec.Code, rec.Body.String())
			}
			if svc.IsRefreshTokenLive(live) {
				t.Fatal("200 returned but refresh token is still live -- revocation did not take effect")
			}
			if !rdb.hasPrefix("oauth:revoked:") {
				t.Fatal("denylist entry not written")
			}

			// 2. Replay: the gate must now refuse the dead token.
			if rec := revokeReq(t, h, route, form); rec.Code != http.StatusUnauthorized {
				t.Fatalf("replayed revoked token: got %d, want 401", rec.Code)
			}

			// 3. Garbage / unknown inputs stay 401.
			for name, f := range map[string]string{
				"unknown opaque": "token=totally-unknown-opaque-value",
				"jwt garbage":    "token=" + url.QueryEscape("eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln"),
				"missing token":  "token_type_hint=refresh_token",
			} {
				if rec := revokeReq(t, h, route, f); rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s: got %d, want 401", name, rec.Code)
				}
			}
		})
	}
}

func revokeReq(t *testing.T, h http.Handler, route, form string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
