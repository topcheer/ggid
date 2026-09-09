package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// (#450 R237 sa-103) the global MFA config pointer swap must be race-free
// under concurrent GET/PUT (the one #445-family straggler, in auth).
func TestMFAConfig_ConcurrentGetPutNoRace(t *testing.T) {
	h := &Handler{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/mfa/config", nil)
			req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
			w := httptest.NewRecorder()
			h.handleMFAConfig(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("get: %d", w.Code)
			}
			var cfg MFAConfig
			if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
				t.Errorf("torn read: %v", err)
			}
		}()
		go func(n int) {
			defer wg.Done()
			body := `{"enforced_roles":["admin"],"enforced_for_all":true,"allowed_factors":["totp"]}`
			req := httptest.NewRequest(http.MethodPut, "/mfa/config", io.NopCloser(strings.NewReader(body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.handleMFAConfig(w, req)
			_ = n
		}(i)
	}
	wg.Wait()
}
