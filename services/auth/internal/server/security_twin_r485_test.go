package server

// (R485 sa-59 F1/F4) pins:
// 1. The /api/v1/security/password-policy face must MERGE into the live
//    policy, not replace the whole struct - the whole-struct write used to
//    zero MaxLength (long-password DoS bound), LockDuration (bruteforce
//    lockout window) and MaxAgeDays (password aging) on every save.
// 2. The /api/v1/providers/password-policy config face must require
//    platform:admin for instance/app scope (defaulted scope included) and
//    for cross-tenant writes - a tenant:admin used to land on the global
//    row and weaken every tenant's policy.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
)

func TestSecurityPasswordPolicy_MergeSemantics_R485(t *testing.T) {
	svc := service.NewAuthService(&conf.Config{Password: conf.PasswordPolicy{
		MaxLength:    128,
		LockDuration: 15 * time.Minute,
		MaxAgeDays:   90,
	}}, nil, nil, nil, nil, nil, service.NewRateLimiter(nil), nil, nil)
	h := &Handler{authSvc: svc}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/security/password-policy",
		strings.NewReader(`{"min_length":12,"max_attempts":5}`))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.securityPasswordPolicy(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("platform:admin PUT must 200, got %d", w.Code)
	}
	got := svc.PasswordPolicy()
	if got.MinLength != 12 {
		t.Fatalf("requested field must be applied, min_length=%d", got.MinLength)
	}
	if got.MaxLength != 128 || got.LockDuration != 15*time.Minute || got.MaxAgeDays != 90 {
		t.Fatalf("untouched defenses must survive the save: max_length=%d lock=%v max_age=%d",
			got.MaxLength, got.LockDuration, got.MaxAgeDays)
	}
}

func TestProvidersPasswordPolicy_ScopeEscalation_R485(t *testing.T) {
	h := &Handler{}
	put := func(scopes, body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/providers/password-policy",
			strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		w := httptest.NewRecorder()
		h.handlePasswordPolicyConfig(w, req)
		return w.Code
	}
	// scope omitted defaults to instance: the global row. tenant:admin
	// must NOT reach it.
	if c := put("tenant:admin", `{"policy":{"min_length":12}}`); c != http.StatusForbidden {
		t.Fatalf("tenant:admin default-scope (instance) PUT must 403, got %d", c)
	}
	// explicit instance scope, same rule.
	if c := put("tenant:admin", `{"scope":"instance","policy":{"min_length":12}}`); c != http.StatusForbidden {
		t.Fatalf("tenant:admin instance-scope PUT must 403, got %d", c)
	}
	// cross-tenant write: tenant:admin of another tenant must not pass.
	if c := put("tenant:admin", `{"scope":"tenant","tenant_id":"33333333-3333-3333-3333-333333333333","policy":{"min_length":12}}`); c != http.StatusForbidden {
		t.Fatalf("tenant:admin cross-tenant PUT must 403, got %d", c)
	}
	// platform:admin reaches the DB dependency leg (nil pool -> 503),
	// proving the scope gate no longer blocks it.
	if c := put("platform:admin", `{"scope":"instance","policy":{"min_length":12}}`); c != http.StatusServiceUnavailable {
		t.Fatalf("platform:admin instance PUT must reach the pool check (503 with nil pool), got %d", c)
	}
}
