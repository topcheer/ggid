package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// newMetricsTestGateway builds a gateway whose trusted_proxies list covers the
// simulated ingress pod CIDR (10.42.0.0/16), mirroring the ggid.dev k3s setup.
func newMetricsTestGateway(t *testing.T) *Gateway {
	t.Helper()
	cfg := config.Default()
	cfg.Routes = map[string]string{}
	cfg.TrustedProxies = []string{"10.42.0.0/16"}
	cfg.MetricsExpose = true // operator opt-in; see TestMetrics_DisabledByDefault
	jwks, err := middleware.NewJWKSClient("", testAdminPubPath)
	if err != nil {
		t.Fatalf("failed to create JWKS client: %v", err)
	}
	return New(cfg, jwks)
}

// (pentest 2026-12 S2-5) /metrics exposed the full route inventory and
// business counters to anonymous callers on the public ingress. It must only
// be served to in-cluster scrapers.
func TestMetrics_OnlyInClusterCallers(t *testing.T) {
	gw := newMetricsTestGateway(t)
	handler := gw.Handler()

	cases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		wantCode   int
	}{
		{
			name:       "pod-direct ServiceMonitor scrape is served",
			remoteAddr: "10.42.3.9:54321",
			wantCode:   http.StatusOK,
		},
		{
			name:       "loopback caller is served",
			remoteAddr: "127.0.0.1:40000",
			wantCode:   http.StatusOK,
		},
		{
			name:       "public client through trusted ingress is refused",
			remoteAddr: "10.42.0.7:443",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.9"},
			wantCode:   http.StatusNotFound,
		},
		{
			name:       "public client through trusted ingress with spoofed left entries is refused",
			remoteAddr: "10.42.0.7:443",
			headers:    map[string]string{"X-Forwarded-For": "10.0.0.1, 127.0.0.1, 203.0.113.9"},
			wantCode:   http.StatusNotFound,
		},
		{
			name:       "public peer without forwarding headers is refused",
			remoteAddr: "198.51.100.4:40000",
			wantCode:   http.StatusNotFound,
		},
		{
			name:       "in-cluster caller via trusted ingress is served",
			remoteAddr: "10.42.0.7:443",
			headers:    map[string]string{"X-Forwarded-For": "10.42.2.2"},
			wantCode:   http.StatusOK,
		},
		{
			// trusted_proxies misconfigured (ingress CIDR not listed): the
			// request still carries the ingress-appended XFF, so it must not
			// be mistaken for a pod-direct scrape.
			name:       "forwarded request via untrusted peer is refused (misconfig-safe)",
			remoteAddr: "10.43.0.7:443",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.9"},
			wantCode:   http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if rr.Code != tc.wantCode {
				t.Fatalf("status: got %d want %d (body: %q)", rr.Code, tc.wantCode, rr.Body.String())
			}
			body := rr.Body.String()
			if tc.wantCode == http.StatusOK {
				if !strings.Contains(body, "go_") && !strings.Contains(body, "ggid_http_requests_total") {
					t.Fatalf("expected Prometheus exposition from in-cluster caller, got %q", body)
				}
			} else if strings.Contains(body, "ggid_http") || strings.Contains(body, "path=") {
				t.Fatalf("refused response must not leak metrics, got %q", body)
			}
		})
	}
}

// (S2-5 retest, 2026-12) The ggid.dev ingress SNATs the client to a node IP
// before the gateway, so the live public request arrived as peer=10.42.0.9
// with a PRIVATE XFF - indistinguishable from the in-cluster-via-ingress
// case above - and the caller heuristic served it. Exposure must therefore
// be opt-in: with the default config nobody gets metrics, whichever way the
// request was forwarded.
func TestMetrics_DisabledByDefault(t *testing.T) {
	jwks, err := middleware.NewJWKSClient("", testAdminPubPath)
	if err != nil {
		t.Fatalf("failed to create JWKS client: %v", err)
	}
	cfg := config.Default()
	if cfg.MetricsExpose {
		t.Fatalf("config.Default() must not expose metrics")
	}
	cfg.Routes = map[string]string{}
	cfg.TrustedProxies = []string{"10.42.0.0/16"} // same list as the live deployment
	gw := New(cfg, jwks)
	handler := gw.Handler()

	cases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
	}{
		{name: "pod-direct scrape", remoteAddr: "10.42.3.9:54321"},
		{name: "loopback", remoteAddr: "127.0.0.1:40000"},
		// Exact shape of the live public request after ingress SNAT.
		{name: "public client SNATed by ingress (live shape)", remoteAddr: "10.42.0.9:33518", headers: map[string]string{"X-Forwarded-For": "10.42.0.1", "X-Real-Ip": "10.42.0.1"}},
		{name: "public client with public XFF", remoteAddr: "10.42.0.9:33518", headers: map[string]string{"X-Forwarded-For": "203.0.113.9"}},
		{name: "public peer, no headers", remoteAddr: "198.51.100.4:40000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotFound {
				t.Fatalf("status: got %d want 404 (body: %q)", rr.Code, rr.Body.String())
			}
			if body := rr.Body.String(); strings.TrimSpace(body) != "404 page not found" {
				t.Fatalf("expected stock 404 body, got %q", body)
			}
		})
	}
}

// A refused /metrics response must not reveal that the endpoint exists at all
// beyond a stock 404 (no route names, no "metrics" hint in the body).
func TestMetrics_RefusalBodyIsGeneric(t *testing.T) {
	gw := newMetricsTestGateway(t)
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "10.42.0.7:443"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	rr := httptest.NewRecorder()
	gw.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("expected text/plain 404 body, got Content-Type %q", got)
	}
	if body := rr.Body.String(); strings.TrimSpace(body) != "404 page not found" {
		t.Fatalf("expected stock 404 body, got %q", body)
	}
}
