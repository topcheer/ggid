package middleware

// (#718 F2 R34 companion) tier selection: pro/enterprise TierOverrides were
// structurally unreachable (WithTier had zero non-test callers). The plan
// resolver now feeds verified tenants their plan; unverified tenants must
// stay on the free burst.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakePlanResolver struct {
	plan   string
	asked  int
	lastID string
}

func (f *fakePlanResolver) TenantPlan(tenantID string) string {
	f.asked++
	f.lastID = tenantID
	return f.plan
}

func TestTenantMiddleware_PlanResolverTierSelection_R34(t *testing.T) {
	// free: 2 tokens / 0 refill; pro: 100 tokens - one request must pass
	// under pro where free would be exhausted, and vice versa.
	cfg := &BucketRateLimitConfig{
		DefaultMaxTokens:    2,
		DefaultRefillPerSec: 0,
		TierOverrides: map[string]BucketTierConfig{
			"free": {MaxTokens: 2, RefillPerSec: 0},
			"pro":  {MaxTokens: 100, RefillPerSec: 0},
		},
	}
	newReq := func(verified bool) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/anything", nil)
		ctx := context.WithValue(r.Context(), TenantIDKey, "11111111-1111-1111-1111-111111111111")
		if verified {
			ctx = context.WithValue(ctx, TenantVerifiedKey, true)
		}
		return r.WithContext(ctx)
	}

	t.Run("verified pro tenant gets the pro burst", func(t *testing.T) {
		tbl := NewTenantBucketLimiter(cfg)
		tbl.SetTenantPlanResolver(&fakePlanResolver{plan: "pro"})
		handler := tbl.TenantMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		for i := 0; i < 50; i++ { // free (2 tokens) would 429 long before 50
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, newReq(true))
			if rr.Code != http.StatusOK {
				t.Fatalf("pro-tier request %d: want 200, got %d", i, rr.Code)
			}
		}
	})

	t.Run("unverified tenant stays on free despite pro plan", func(t *testing.T) {
		tbl := NewTenantBucketLimiter(cfg)
		fr := &fakePlanResolver{plan: "pro"}
		tbl.SetTenantPlanResolver(fr)
		handler := tbl.TenantMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		for i := 0; i < 5; i++ { // free = 2 tokens -> 429 by the third
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, newReq(false))
			if i >= 2 && rr.Code != http.StatusTooManyRequests {
				t.Fatalf("unverified request %d: want 429 (free clamp), got %d", i, rr.Code)
			}
		}
		if fr.asked != 0 {
			t.Fatalf("resolver must not be consulted for unverified tenants, asked %d times", fr.asked)
		}
	})

	t.Run("unknown plan value falls back to free", func(t *testing.T) {
		tbl := NewTenantBucketLimiter(cfg)
		tbl.SetTenantPlanResolver(&fakePlanResolver{plan: "gold-platinum"}) // not in enum
		handler := tbl.TenantMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		for i := 0; i < 5; i++ {
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, newReq(true))
			if i >= 2 && rr.Code != http.StatusTooManyRequests {
				t.Fatalf("unknown plan request %d: want 429 (free fallback), got %d", i, rr.Code)
			}
		}
	})
}
