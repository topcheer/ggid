package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#MEDIUM-2) The anonymous tenant self-registration endpoint needs a far
// stricter per-IP budget than the shared anonymous bucket. The override is an
// exact-path match with its OWN bucket key, so a caller cannot refill it by
// hitting other routes first, and other routes are unaffected.
func TestTenantBucketLimiter_RouteOverride_PerIPBudget(t *testing.T) {
	limiter := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens:    1000, // generic bucket effectively unlimited
		DefaultRefillPerSec: 1000,
		RouteOverrides: map[string]BucketTierConfig{
			SelfRegisterPath: {MaxTokens: 2, RefillPerSec: 0.0001}, // ~1 token / 2.8h
		},
	})

	passed := 0
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		passed++
		w.WriteHeader(http.StatusCreated)
	}))

	call := func(path, ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = ip + ":1234"
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 2 allowed, 3rd limited for ONE ip
	for i := 0; i < 2; i++ {
		if rr := call(SelfRegisterPath, "203.0.113.10"); rr.Code != http.StatusCreated {
			t.Fatalf("req %d: want 201, got %d", i+1, rr.Code)
		}
	}
	rr := call(SelfRegisterPath, "203.0.113.10")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd self-register from same ip: want 429, got %d", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After header")
	}
	if passed != 2 {
		t.Fatalf("handler reached %d times, want 2", passed)
	}

	// Another ip has its own bucket
	if rr := call(SelfRegisterPath, "198.51.100.7"); rr.Code != http.StatusCreated {
		t.Fatalf("other ip: want 201, got %d", rr.Code)
	}

	// Other paths on the FIRST ip are untouched (separate bucket + generic cfg)
	if rr := call("/api/v1/identity/tenants", "203.0.113.10"); rr.Code != http.StatusCreated {
		t.Fatalf("generic path on limited ip: want 201, got %d", rr.Code)
	}
	// Path is an exact match, not a prefix
	if rr := call(SelfRegisterPath+"/extra", "203.0.113.10"); rr.Code != http.StatusCreated {
		t.Fatalf("sub-path must not consume the route bucket, got %d", rr.Code)
	}

	// Sanity: the default config ships an override for the real route
	def := DefaultBucketRateLimitConfig()
	if _, ok := def.RouteOverrides[SelfRegisterPath]; !ok {
		t.Fatalf("DefaultBucketRateLimitConfig has no override for %s", SelfRegisterPath)
	}
}

// The env knob can tighten/loosen the budget and 0 disables the override.
func TestTenantBucketLimiter_RouteOverride_EnvTunable(t *testing.T) {
	t.Setenv("GATEWAY_SELF_REGISTER_RATE_PER_HOUR", "0")
	if ov, ok := selfRegisterRouteLimit(); ok {
		t.Fatalf("rate 0 must disable the override, got %+v", ov)
	}
	t.Setenv("GATEWAY_SELF_REGISTER_RATE_PER_HOUR", "20")
	ov, ok := selfRegisterRouteLimit()
	if !ok || ov.MaxTokens != 20 || ov.RefillPerSec != 20.0/3600 {
		t.Fatalf("want 20/h bucket, got %+v enabled=%v", ov, ok)
	}
}
