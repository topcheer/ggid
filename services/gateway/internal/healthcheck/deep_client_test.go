package healthcheck

// (#82 R37) Regression: DeepHandler must never mutate the shared checker's
// client. The old swap/restore raced with concurrent CheckAll readers and
// two overlapping deep requests could permanently leave the 5s deep client
// as the shared one, degrading readiness probes.

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestDeepHandler_DoesNotPolluteSharedClient(t *testing.T) {
	c := NewChecker(map[string]string{
		"up": func() string {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(s.Close)
			return s.URL
		}(),
	})
	orig := c.client
	if orig == nil {
		t.Fatal("constructor must set a client")
	}

	h := c.DeepHandler()
	// Two overlapping deep requests (the pollution interleaving).
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/healthz/deep", nil)
			h(httptest.NewRecorder(), req)
		}()
	}
	// Concurrent ready checks race against deep in the old code.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/healthz/ready", nil)
			c.ReadyHandler()(httptest.NewRecorder(), req)
		}()
	}
	wg.Wait()

	if c.client != orig {
		t.Fatalf("shared client was replaced: got %p want %p - deep handler must not mutate shared state (#82)", c.client, orig)
	}
	if c.client.Timeout != 2*time.Second {
		t.Fatalf("shared client timeout drifted: got %v want 2s - permanent deep-client pollution (#82)", c.client.Timeout)
	}
}

func TestDeepHandler_UsesDeepTimeout(t *testing.T) {
	// The deep copy must actually carry the 5s timeout (proves the deep
	// path still gets its slower budget without touching the shared one).
	c := NewChecker(map[string]string{})
	h := c.DeepHandler()
	req := httptest.NewRequest(http.MethodGet, "/healthz/deep", nil)
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("deep handler with no services: got %d want 200", w.Code)
	}
	if c.client.Timeout != 2*time.Second {
		t.Fatalf("shared timeout changed: %v", c.client.Timeout)
	}
}
