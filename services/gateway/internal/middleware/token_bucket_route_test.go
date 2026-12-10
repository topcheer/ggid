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

	// Sanity: the default config ships overrides for both real anonymous routes
	def := DefaultBucketRateLimitConfig()
	if _, ok := def.RouteOverrides[SelfRegisterPath]; !ok {
		t.Fatalf("DefaultBucketRateLimitConfig has no override for %s", SelfRegisterPath)
	}
	if _, ok := def.RouteOverrides[OAuthTokenPath]; !ok {
		t.Fatalf("DefaultBucketRateLimitConfig has no override for %s", OAuthTokenPath)
	}
}

// (#s2-3) The token endpoint must NOT share the anonymous free-tier bucket:
// sustained password-grant attempts from one IP are capped by the dedicated
// route bucket, and other anonymous routes keep their own (larger) budget.
func TestTenantBucketLimiter_OAuthTokenRouteOverride(t *testing.T) {
	limiter := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens:    20, // the old effective budget for /oauth/token
		DefaultRefillPerSec: 1000,
		RouteOverrides: map[string]BucketTierConfig{
			OAuthTokenPath: {MaxTokens: 10, RefillPerSec: 0.0001}, // ~1 token / 2.8h
		},
	})

	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	call := func(path, ip string) int {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = ip + ":1234"
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}

	const ip = "203.0.113.20"
	limited := 0
	for i := 0; i < 12; i++ {
		if call(OAuthTokenPath, ip) == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 2 {
		t.Fatalf("want exactly 2 of 12 token requests limited (10-token bucket), got %d", limited)
	}
	// The 11th password-grant attempt must not have leaked into the generic
	// bucket: an unrelated anonymous route from the same IP still passes.
	if rr := call("/api/v1/auth/login", ip); rr != http.StatusCreated {
		t.Fatalf("generic path after token burst: want 201, got %d", rr)
	}
	// Path is an exact match.
	if rr := call(OAuthTokenPath+"/revoke", ip); rr != http.StatusCreated {
		t.Fatalf("sub-path must not consume the route bucket, got %d", rr)
	}
}

// The env knob can tighten/loosen the token-endpoint budget; 0 disables it.
func TestTenantBucketLimiter_OAuthTokenRouteOverride_EnvTunable(t *testing.T) {
	t.Setenv("GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE", "0")
	if ov, ok := oauthTokenRouteLimit(); ok {
		t.Fatalf("rate 0 must disable the override, got %+v", ov)
	}
	t.Setenv("GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE", "60")
	ov, ok := oauthTokenRouteLimit()
	if !ok || ov.MaxTokens != 60 || ov.RefillPerSec != 1 {
		t.Fatalf("want 60/min bucket (1/s refill), got %+v enabled=%v", ov, ok)
	}
	t.Setenv("GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE", "not-a-number")
	ov, ok = oauthTokenRouteLimit()
	if !ok || ov.MaxTokens != 30 {
		t.Fatalf("invalid env must fall back to 30/min default, got %+v enabled=%v", ov, ok)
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

// User registration is bounded per client address on its own bucket: one
// account per request, anonymously. The general bucket allows hundreds a
// minute; this one allows a burst and then a trickle.
func TestTenantBucketLimiter_UserRegisterRouteOverride(t *testing.T) {
	limiter := NewTenantBucketLimiter(&BucketRateLimitConfig{
		DefaultMaxTokens:    1000, // generic bucket effectively unlimited
		DefaultRefillPerSec: 1000,
		RouteOverrides: map[string]BucketTierConfig{
			UserRegisterPath: {MaxTokens: 3, RefillPerSec: 0.0001},
		},
	})
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	call := func(path, ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = ip + ":1234"
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	const ip = "203.0.113.30"
	for i := 0; i < 3; i++ {
		if rr := call(UserRegisterPath, ip); rr.Code != http.StatusCreated {
			t.Fatalf("registration %d: want 201, got %d", i+1, rr.Code)
		}
	}
	rr := call(UserRegisterPath, ip)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("fourth registration from one address: got %d (Retry-After %q), want 429 with Retry-After", rr.Code, rr.Header().Get("Retry-After"))
	}
	// Another address has its own budget, and other routes are unaffected.
	if rr := call(UserRegisterPath, "198.51.100.7"); rr.Code != http.StatusCreated {
		t.Fatalf("other address: want 201, got %d", rr.Code)
	}
	if rr := call("/api/v1/auth/verify", ip); rr.Code != http.StatusCreated {
		t.Fatalf("login from the limited address: want 201, got %d", rr.Code)
	}
}

func TestTenantBucketLimiter_UserRegisterRouteOverride_DefaultsAndKnob(t *testing.T) {
	for _, env := range []string{"GATEWAY_REGISTER_RATE_PER_HOUR", "GATEWAY_RATE_LIMIT_TOKENS"} {
		t.Setenv(env, "")
	}
	def := DefaultBucketRateLimitConfig()
	ov, ok := def.RouteOverrides[UserRegisterPath]
	if !ok || ov.MaxTokens != 60 || ov.RefillPerSec != 60.0/3600 {
		t.Fatalf("default budget for %s = %+v enabled=%v, want 60 per hour", UserRegisterPath, ov, ok)
	}
	// Loosening the general limit must not loosen this one.
	t.Setenv("GATEWAY_RATE_LIMIT_TOKENS", "100000")
	if ov := DefaultBucketRateLimitConfig().RouteOverrides[UserRegisterPath]; ov.MaxTokens != 60 {
		t.Fatalf("the general knob leaked into the registration budget: %+v", ov)
	}

	t.Setenv("GATEWAY_REGISTER_RATE_PER_HOUR", "0")
	if ov, ok := userRegisterRouteLimit(); ok {
		t.Fatalf("rate 0 must disable the override, got %+v", ov)
	}
	t.Setenv("GATEWAY_REGISTER_RATE_PER_HOUR", "200")
	if ov, ok := userRegisterRouteLimit(); !ok || ov.MaxTokens != 200 || ov.RefillPerSec != 200.0/3600 {
		t.Fatalf("want a 200/hour budget, got %+v enabled=%v", ov, ok)
	}
	t.Setenv("GATEWAY_REGISTER_RATE_PER_HOUR", "not-a-number")
	if ov, ok := userRegisterRouteLimit(); !ok || ov.MaxTokens != 60 {
		t.Fatalf("an unparsable value must fall back to 60, got %+v enabled=%v", ov, ok)
	}
}
