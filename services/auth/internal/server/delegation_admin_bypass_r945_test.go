package server

// (#945 R54) delegation admin-bypass nail: delegationCreate's scope-subset
// check used to let BOTH platform:admin and tenant:admin delegate scopes the
// delegator does not hold - a tenant admin could mint platform:admin (or any
// unheld scope) for an arbitrary delegatee. The bypass is now platform-only;
// tenant:admin must hold what they delegate (the #125 R52 subset canon).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func r945CreateReq(scopes string) *http.Request {
	body := `{"delegatee_id":"22222222-2222-2222-2222-222222222222","scopes":["platform:admin"],"expires_at":"` +
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/delegations", strings.NewReader(body))
	req.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", scopes)
	return req.WithContext(tenant.WithContext(req.Context(), &tenant.Context{
		TenantID: uuid.MustParse("33333333-3333-3333-3333-333333333333"),
	}))
}

// TestDelegationCreate_TenantAdminNoBypass_R945: the core escalation leg -
// tenant:admin requesting an UNHELD scope must 403 at the gate (the old
// contract minted it). Runs against a zero-value repo: the 403 returns
// before repo.Create, so no pool is needed.
func TestDelegationCreate_TenantAdminNoBypass_R945(t *testing.T) {
	h := &Handler{delRepo: &delegationRepo{}}
	w := httptest.NewRecorder()
	h.handleDelegations(w, r945CreateReq("tenant:admin"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin delegating an unheld scope must 403, got %d body=%s", w.Code, w.Body.String())
	}
}

// TestDelegationCreate_OrdinaryUserSubsetCanon_R945: the #125 canon must not
// regress - an ordinary user delegating an unheld scope stays 403.
func TestDelegationCreate_OrdinaryUserSubsetCanon_R945(t *testing.T) {
	h := &Handler{delRepo: &delegationRepo{}}
	w := httptest.NewRecorder()
	h.handleDelegations(w, r945CreateReq("users:read"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("ordinary user delegating an unheld scope must 403, got %d", w.Code)
	}
}

// TestDelegationCreate_PlatformAdminPassesGate_R945: platform:admin still
// bypasses the subset check. Discriminator: an unreachable-pool repo makes
// Create fail with 500 - reaching the repo at all proves the gate passed
// (a 403 would mean the gate wrongly blocked the platform admin).
func TestDelegationCreate_PlatformAdminPassesGate_R945(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://nobody:nopass@127.0.0.1:1/r945?sslmode=disable")
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.ConnectTimeout = 2 * time.Second
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("lazy pool: %v", err)
	}
	defer pool.Close()

	h := &Handler{delRepo: &delegationRepo{pool: pool}}
	w := httptest.NewRecorder()
	h.handleDelegations(w, r945CreateReq("platform:admin"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("platform:admin must pass the gate and reach the repo (unreachable DB -> 500), got %d body=%s", w.Code, w.Body.String())
	}
}
