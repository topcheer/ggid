package middleware

// (#123 R51) Regression: the stage-2 tenant limiter keys on VERIFIED
// context claims - anonymous requests pass through, authenticated ones
// trip 429 when the bucket is drained.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTenantMiddleware_AnonymousPassthrough(t *testing.T) {
	tbl := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens: 1, DefaultRefillPerSec: 0,
	})
	called := false
	mw := tbl.TenantMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/anything", nil)
	w := httptest.NewRecorder()
	mw.ServeHTTP(w, req)
	if !called || w.Code != http.StatusOK {
		t.Errorf("anonymous request must pass through, got called=%v code=%d", called, w.Code)
	}
}

func TestTenantMiddleware_VerifiedTenantTrips429(t *testing.T) {
	tbl := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens: 1, DefaultRefillPerSec: 0, // one-shot bucket, no refill
	})
	codes := []int{}
	mw := tbl.TenantMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
		ctx := context.WithValue(req.Context(), TenantIDKey, "t-verified")
		ctx = context.WithValue(ctx, UserIDKey, "u-verified")
		req = req.WithContext(ctx)
		w := httptest.NewRecorder()
		mw.ServeHTTP(w, req)
		codes = append(codes, w.Code)
	}
	if codes[0] != http.StatusOK || codes[1] != http.StatusTooManyRequests {
		t.Errorf("want [200 429], got %v (#123 stage-2)", codes)
	}
}
