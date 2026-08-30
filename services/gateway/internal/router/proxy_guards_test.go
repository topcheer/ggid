package router

// (#67 R32) Regression: hand-routed proxy invocations must go through
// serveProxiedWithGuards so the per-route timeout and circuit-breaker
// guards apply (previously raw-context direct proxy calls could hang a
// client forever on a stuck upstream).

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gwmw "github.com/ggid/ggid/services/gateway/internal/middleware"
)

func TestServeProxiedWithGuards_AppliesRouteTimeout(t *testing.T) {
	done := make(chan struct{})
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		<-r.Context().Done() // hang until the guard cancels us
		w.WriteHeader(http.StatusOK)
	})
	gw := &Gateway{
		timeouts:        map[string]time.Duration{"/api/v1/identity/tenants/": 50 * time.Millisecond},
		circuitRegistry: gwmw.NewCircuitRegistry(gwmw.CircuitConfig{}),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/00000000-0000-0000-0000-000000000001", nil)
	w := httptest.NewRecorder()

	served := make(chan struct{})
	go func() {
		gw.serveProxiedWithGuards(w, req, "/api/v1/identity/tenants/", backend)
		close(served)
	}()

	select {
	case <-done:
		// guard canceled the backend context: correct
	case <-time.After(2 * time.Second):
		t.Fatal("route timeout never canceled the upstream context - guard not applied")
	}
	<-served
}

func TestServeProxiedWithGuards_NoTimeoutEntryPassthrough(t *testing.T) {
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Err() != nil {
			t.Error("context must not be pre-canceled when no timeout is configured")
		}
		w.WriteHeader(http.StatusOK)
	})
	gw := &Gateway{
		timeouts:        map[string]time.Duration{},
		circuitRegistry: gwmw.NewCircuitRegistry(gwmw.CircuitConfig{}),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/x", nil)
	w := httptest.NewRecorder()
	gw.serveProxiedWithGuards(w, req, "/api/v1/identity/tenants/", backend)
	if w.Code != http.StatusOK {
		t.Fatalf("expected passthrough 200, got %d", w.Code)
	}
}
