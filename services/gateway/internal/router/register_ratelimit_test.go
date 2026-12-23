package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// newRegisterRateLimitGateway builds the gateway with its real chain and a
// backend that accepts every registration, so that any 429 comes from the
// gateway and not from the auth service.
func newRegisterRateLimitGateway(t *testing.T) (http.Handler, *int32) {
	t.Helper()
	var reached int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reached, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(backend.Close)

	cfg := config.Default()
	cfg.Routes = map[string]string{"/api/v1/auth": backend.URL}
	jwks, err := middleware.NewJWKSClient("", "")
	if err != nil {
		t.Fatalf("JWKS client: %v", err)
	}
	return New(cfg, jwks).Handler(), &reached
}

// Registrations through the real gateway chain are bounded per client
// address: once the budget is spent the request is refused at the gateway
// and never reaches the auth service.
func TestRegisterRateLimit_ThroughGatewayChain(t *testing.T) {
	for _, env := range []string{"GATEWAY_RATE_LIMIT_TOKENS", "GATEWAY_RATE_LIMIT_REFILL", "GATEWAY_TRUST_PROXY"} {
		t.Setenv(env, "")
	}
	t.Setenv("GATEWAY_REGISTER_RATE_PER_HOUR", "5")
	handler, reached := newRegisterRateLimitGateway(t)

	call := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(`{"email":"a@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":41234"
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	const ip = "203.0.113.44"
	for i := 0; i < 5; i++ {
		if rr := call(ip); rr.Code != http.StatusCreated {
			t.Fatalf("registration %d: want 201, got %d", i+1, rr.Code)
		}
	}
	rr := call(ip)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("sixth registration: got %d (Retry-After %q), want 429 with Retry-After", rr.Code, rr.Header().Get("Retry-After"))
	}
	if got := atomic.LoadInt32(reached); got != 5 {
		t.Fatalf("auth service saw %d registrations, want 5: the refused request must stop at the gateway", got)
	}
	// Another address is not affected.
	if rr := call("198.51.100.9"); rr.Code != http.StatusCreated {
		t.Fatalf("other address: want 201, got %d", rr.Code)
	}
}

// With the default budget the override is active, i.e. the endpoint is not
// left to the general bucket by a construction-order mistake.
func TestRegisterRateLimit_DefaultConfigCarriesTheBudget(t *testing.T) {
	for _, env := range []string{"GATEWAY_RATE_LIMIT_TOKENS", "GATEWAY_RATE_LIMIT_REFILL", "GATEWAY_REGISTER_RATE_PER_HOUR"} {
		t.Setenv(env, "")
	}
	_, ok := middleware.DefaultBucketRateLimitConfig().RouteOverrides[middleware.UserRegisterPath]
	if !ok {
		t.Fatalf("default config has no budget for %s", middleware.UserRegisterPath)
	}
}
