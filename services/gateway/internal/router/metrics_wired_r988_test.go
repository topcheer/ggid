package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// (#988 R69) pin: MetricsMiddleware must be mounted in the production
// Handler() chain. Pre-fix it had ZERO production references — the sole
// writer of ggid_http_requests_total/ggid_http_duration_seconds was never
// called, /metrics only ever exposed go_* runtime gauges, and every business
// alert rule evaluated on an empty set. After a request through Handler(),
// the ggid_http_requests_total family must carry a sample for that path.
func TestHandlerChain_MountsMetricsMiddleware_r988(t *testing.T) {
	gw := newTestGateway(t)
	handler := gw.Handler()

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for /healthz, got %d", rr.Code)
	}

	found := false
	mfs, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather failed: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "ggid_http_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "path" && lp.GetValue() == "/healthz" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("ggid_http_requests_total has no sample for path=/healthz — MetricsMiddleware is not mounted in Handler()")
	}
}

// (#988 R69) /metrics itself must stay uncounted (middleware self-excludes
// it) so the scrape endpoint does not inflate its own request counters.
func TestHandlerChain_MetricsSelfExcluded_r988(t *testing.T) {
	gw := newTestGateway(t)
	handler := gw.Handler()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "10.42.0.5:54321" // in-cluster scraper (public peers get 404)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for /metrics, got %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "path=\"/metrics\"") {
		t.Fatal("/metrics scrape must not record itself in ggid_http_* counters")
	}
}
