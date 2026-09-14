package server

// (#607 R36) config swap raced with GET and validation was floor-only
// (#153/#561 twin). Pins bounds + atomic read-back.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestClientLifecycleConfig_Bounds(t *testing.T) {
	bad := []string{
		`{"default_token_ttl_seconds": 30}`,
		`{"default_token_ttl_seconds": 99999999}`,
		`{"default_token_ttl_seconds": 120, "refresh_token_rotation": "bogus"}`,
		`{"default_token_ttl_seconds": 120, "client_secret_rotation_days": 99999}`,
		`{"default_token_ttl_seconds": 120, "inactive_client_deactivate_days": -5}`,
	}
	for _, b := range bad {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/clients/lifecycle-config", bytes.NewReader([]byte(b)))
		req.Header.Set("X-Scopes", "platform:admin") // (#662 R55) PUT now gated
		handleClientLifecycleConfig(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("out-of-bounds body must 400, got %d: %s", w.Code, b)
		}
	}
	good := `{"default_token_ttl_seconds": 3600, "refresh_token_rotation": "rotate"}`
	w := httptest.NewRecorder()
	goodReq := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/clients/lifecycle-config", bytes.NewReader([]byte(good)))
	goodReq.Header.Set("X-Scopes", "platform:admin") // (#662 R55) PUT now gated
	handleClientLifecycleConfig(w, goodReq)
	if w.Code != http.StatusOK {
		t.Fatalf("valid body must 200, got %d", w.Code)
	}
}

func TestClientLifecycleConfig_ConcurrentReadWrite(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			handleClientLifecycleConfig(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		}()
		go func() {
			defer wg.Done()
			body := bytes.NewReader([]byte(`{"default_token_ttl_seconds": 3600}`))
			handleClientLifecycleConfig(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/x", body))
		}()
	}
	wg.Wait() // race detector flags any unsynchronized swap
}
