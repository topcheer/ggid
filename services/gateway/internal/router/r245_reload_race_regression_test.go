package router

// (#245 R97) regression: reload swaps gw.timeouts/gw.cfg under gw.mu while
// serveProxiedWithGuards and maxBodySize read them per-request. The snapshot
// reads must hold the RLock; a concurrent reload+read must not trip the race
// detector (previously a bare map read vs swap = runtime FATAL).

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

func TestReloadVsHotPathReads_NoRace(t *testing.T) {
	gw := &Gateway{
		timeouts:        map[string]time.Duration{"/api/v1/x": time.Second},
		circuitRegistry: middleware.NewCircuitRegistry(middleware.CircuitConfig{}),
	}
	noop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writer: swap the map like handleReloadRoutes does.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			gw.mu.Lock()
			gw.timeouts = map[string]time.Duration{"/api/v1/x": time.Duration(i) * time.Millisecond}
			gw.mu.Unlock()
		}
		close(stop)
	}()

	// Readers: the two fixed hot paths.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				req := httptest.NewRequest("GET", "/api/v1/x", nil)
				gw.serveProxiedWithGuards(httptest.NewRecorder(), req, "/api/v1/x", noop)
				_ = gw.maxBodySize()
			}
		}()
	}
	wg.Wait()
}
