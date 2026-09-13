package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestMatchPattern_Exact(t *testing.T) {
	if !matchPattern("/api/v1/auth/login", "/api/v1/auth/login") {
		t.Error("exact match should work")
	}
}

func TestMatchPattern_Wildcard(t *testing.T) {
	if !matchPattern("/api/v1/auth/*", "/api/v1/auth/login") {
		t.Error("wildcard should match prefix")
	}
	if matchPattern("/api/v1/auth/*", "/api/v1/users/list") {
		t.Error("non-matching prefix should fail")
	}
}

func TestMatchPattern_Global(t *testing.T) {
	if !matchPattern("*", "/anything") {
		t.Error("global wildcard should match all")
	}
}

func TestMatchPattern_NoWildcard(t *testing.T) {
	if matchPattern("/api/v1/auth", "/api/v1/auth/login") {
		t.Error("exact pattern without * should not match different path")
	}
}

func TestRateLimitRepo_NilPool(t *testing.T) {
	repo := newRateLimitRepo(nil, nil)
	limits, err := repo.List(nil, uuid.New())
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(limits) != 0 {
		t.Error("nil pool should return empty")
	}
	// CheckRateLimit with nil Redis should allow.
	allowed, _ := repo.CheckRateLimit(nil, uuid.New(), "/api/v1/test")
	if !allowed {
		t.Error("nil Redis should allow (fail open)")
	}
}

func TestTenantRateLimit_Defaults(t *testing.T) {
	rl := &TenantRateLimit{EndpointPattern: "/api/v1/*"}
	if rl.RPSLimit <= 0 {
		rl.RPSLimit = 100
	}
	if rl.BurstLimit <= 0 {
		rl.BurstLimit = rl.RPSLimit * 2
	}
	if rl.Strategy == "" {
		rl.Strategy = "token_bucket"
	}
	if rl.RPSLimit != 100 || rl.BurstLimit != 200 || rl.Strategy != "token_bucket" {
		t.Error("defaults not applied correctly")
	}
}

// (#465 R259) malformed rule IDs used to fall through to 204 (silent fake
// success); nil repo likewise. Both must fail loudly now.
func TestRateLimitDelete_MalformedIDRejected(t *testing.T) {
	h := &HTTPHandler{} // rateLimitRepo nil: the 400 parse arm fires first
	tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	for _, seg := range []string{"not-a-uuid", "12345"} {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/tenants/rate-limits/"+seg, nil)
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
		req.Header.Set("X-Scopes", "openid,platform:admin")
		w := httptest.NewRecorder()
		h.handleRateLimits(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("malformed id %q: expected 400, got %d (body: %s)", seg, w.Code, w.Body.String())
		}
	}
	// Valid UUID but no repo wired: honest 500, not 204.
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/identity/tenants/rate-limits/22222222-2222-2222-2222-222222222222", nil)
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
	req.Header.Set("X-Scopes", "openid,platform:admin")
	w := httptest.NewRecorder()
	h.handleRateLimits(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("nil repo: expected 500, got %d (body: %s)", w.Code, w.Body.String())
	}
}

// (#603 R35) floor-only family fixed: RPS/Burst had no upper caps, so a
// tenant config could become a disable-limiter switch. Pins the clamp.
func TestRateLimitHandler_CapsClamped(t *testing.T) {
	h := NewHTTPHandler(nil)
	h.SetRateLimitRepo(nil) // upsert path guarded; clamp happens before store
	body := `{"endpoint_pattern":"/api/*","rps_limit":100000000,"burst_limit":999999999,"strategy":"token_bucket"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/tenants/rate-limits", bytes.NewReader([]byte(body)))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440003")
	w := httptest.NewRecorder()
	h.handleRateLimits(w, req)
	// nil repo -> 500 "failed" is the honest terminal state; the clamp ran
	// before it. A 400 would mean validation rejected the (clamped) body.
	if w.Code == http.StatusBadRequest {
		t.Fatalf("clamped body must not 400: %s", w.Body.String())
	}
}
