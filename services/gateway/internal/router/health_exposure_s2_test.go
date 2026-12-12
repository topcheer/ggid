package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/healthcheck"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// (pentest 2026-12 S2-6) /healthz/deep and /healthz/ready returned the full
// per-service map - every backend route the gateway proxies to, with URLs and
// errors - to anonymous callers on the public ingress. That is an internal
// inventory. The guards are: detailed bodies require the operator opt-in
// (GGID_DEEP_HEALTH_EXPOSE, default off) AND an in-cluster-looking caller.
// Status codes are unchanged so kubelet / load-balancer probes keep working.

const healthLeakProbeSvc = "inventory-leak-probe-svc"

// newHealthTestGateway builds a gateway with one healthy backend whose name is
// used as the leak canary in the response bodies.
func newHealthTestGateway(t *testing.T, deepHealthExpose bool) *Gateway {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(backend.Close)

	cfg := config.Default()
	cfg.Routes = map[string]string{}
	cfg.TrustedProxies = []string{"10.42.0.0/16"} // same list as the live deployment
	cfg.DeepHealthExpose = deepHealthExpose
	jwks, err := middleware.NewJWKSClient("", testAdminPubPath)
	if err != nil {
		t.Fatalf("failed to create JWKS client: %v", err)
	}
	gw := New(cfg, jwks)
	gw.healthChecker = healthcheck.NewChecker(map[string]string{healthLeakProbeSvc: backend.URL + "/healthz"})
	return gw
}

type healthCaller struct {
	name       string
	remoteAddr string
	headers    map[string]string
}

func doHealth(t *testing.T, handler http.Handler, path string, c healthCaller) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = c.remoteAddr
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

var healthCallers = []healthCaller{
	// The ggid.dev reality: the public ingress SNATs the client to a node IP,
	// so the resolved client IP is private and the caller heuristic passes.
	{name: "snat-ingress-public-client", remoteAddr: "10.42.0.7:443", headers: map[string]string{"X-Forwarded-For": "10.42.0.9"}},
	{name: "public-client-public-xff", remoteAddr: "10.42.0.7:443", headers: map[string]string{"X-Forwarded-For": "203.0.113.9"}},
	{name: "public-peer-no-headers", remoteAddr: "198.51.100.4:40000"},
	{name: "pod-direct-kubelet", remoteAddr: "10.42.3.9:54321"},
}

func TestDeepHealth_DefaultOffIs404ForEveryone(t *testing.T) {
	if config.Default().DeepHealthExpose {
		t.Fatalf("config.Default() must not expose detailed health bodies")
	}
	gw := newHealthTestGateway(t, false)
	handler := gw.Handler()
	for _, c := range healthCallers {
		code, body := doHealth(t, handler, "/healthz/deep", c)
		if code != http.StatusNotFound {
			t.Fatalf("%s: /healthz/deep with flag off = %d, want 404", c.name, code)
		}
		if strings.Contains(body, healthLeakProbeSvc) || strings.Contains(body, "services") {
			t.Fatalf("%s: /healthz/deep 404 body leaks inventory: %q", c.name, body)
		}
	}
}

func TestReady_DefaultOffIsAggregateOnly(t *testing.T) {
	gw := newHealthTestGateway(t, false)
	handler := gw.Handler()
	for _, path := range []string{"/healthz/ready", "/readyz"} {
		for _, c := range healthCallers {
			code, body := doHealth(t, handler, path, c)
			if code != http.StatusOK {
				t.Fatalf("%s %s: readiness with flag off = %d, want 200 (status code must stay probe-compatible)", c.name, path, code)
			}
			if strings.Contains(body, healthLeakProbeSvc) || strings.Contains(body, "\"services\"") ||
				strings.Contains(body, "uptime") || strings.Contains(body, "checked_at") {
				t.Fatalf("%s %s: aggregate readiness body leaks inventory: %q", c.name, path, body)
			}
			if !strings.Contains(body, `"healthy"`) {
				t.Fatalf("%s %s: aggregate body missing status: %q", c.name, path, body)
			}
		}
	}
}

func TestDeepHealth_OptInStillRefusesPublicCallers(t *testing.T) {
	gw := newHealthTestGateway(t, true)
	handler := gw.Handler()
	for _, c := range []healthCaller{healthCallers[1], healthCallers[2]} { // demonstrably public
		if code, body := doHealth(t, handler, "/healthz/deep", c); code != http.StatusNotFound {
			t.Fatalf("%s: /healthz/deep = %d %q, want 404", c.name, code, body)
		}
		if code, body := doHealth(t, handler, "/healthz/ready", c); code != http.StatusOK || strings.Contains(body, "\"services\"") {
			t.Fatalf("%s: /healthz/ready = %d %q, want 200 aggregate-only", c.name, code, body)
		}
	}
}

func TestDeepHealth_OptInServesInClusterCaller(t *testing.T) {
	gw := newHealthTestGateway(t, true)
	handler := gw.Handler()
	c := healthCallers[3] // pod-direct kubelet / operator
	code, body := doHealth(t, handler, "/healthz/deep", c)
	if code != http.StatusOK || !strings.Contains(body, healthLeakProbeSvc) {
		t.Fatalf("in-cluster /healthz/deep = %d %q, want 200 with per-service detail", code, body)
	}
	code, body = doHealth(t, handler, "/healthz/ready", c)
	if code != http.StatusOK || !strings.Contains(body, "\"services\"") {
		t.Fatalf("in-cluster /healthz/ready = %d %q, want 200 with per-service detail", code, body)
	}
}

// TestDeepHealth_OptInIsDefeatedBySnatIngress documents the limitation that
// makes "default off" the only safe production posture: once the flag is on,
// an ingress that SNATs the client before the gateway makes a public request
// indistinguishable from an in-cluster one, so the detail IS served publicly.
// Operators enable GGID_DEEP_HEALTH_EXPOSE only behind an in-cluster monitor.
func TestDeepHealth_OptInIsDefeatedBySnatIngress(t *testing.T) {
	gw := newHealthTestGateway(t, true)
	handler := gw.Handler()
	code, body := doHealth(t, handler, "/healthz/deep", healthCallers[0])
	if code != http.StatusOK || !strings.Contains(body, healthLeakProbeSvc) {
		t.Fatalf("documented SNAT behaviour changed (now gated?): %d %q - if the heuristic now blocks this, tighten this test", code, body)
	}
}

func TestSummaryHandler_KeepsStatusCodeWhenUnhealthy(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(dead.Close)
	checker := healthcheck.NewChecker(map[string]string{"down-svc": dead.URL + "/healthz"})
	rec := httptest.NewRecorder()
	checker.SummaryHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/ready", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("summary code = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "down-svc") || !strings.Contains(rec.Body.String(), `"unhealthy"`) {
		t.Fatalf("summary body = %q, want aggregate-only unhealthy", rec.Body.String())
	}
}
