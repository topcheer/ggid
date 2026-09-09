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

// (#445 R234 sa-94) the global config pointer swap must be race-free under
// concurrent GET/PUT. Run with -race to verify; the test also asserts the
// GET never observes a torn/nil config.
func TestImportValidationConfig_ConcurrentGetPutNoRace(t *testing.T) {
	h := &HTTPHandler{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/import-validation-config", nil)
			req.Header.Set("X-Scopes", "platform:admin")
			w := httptest.NewRecorder()
			h.handleImportValidationConfig(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("get: %d", w.Code)
			}
			var cfg ImportValidationConfig
			if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
				t.Errorf("torn read: %v", err)
			}
		}()
		go func(n int) {
			defer wg.Done()
			body := `{"allowed_formats":["csv"],"max_batch_size":` + itoa(n+1) + `,"required_fields":["email"]}`
			req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/import-validation-config", http.NoBody)
			req.Header.Set("X-Scopes", "platform:admin")
			req.Header.Set("Content-Type", "application/json")
			req.Body = io.NopCloser(strings.NewReader(body))
			w := httptest.NewRecorder()
			h.handleImportValidationConfig(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("put: %d", w.Code)
			}
		}(i)
	}
	wg.Wait()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestAccountLinkingConfig_ConcurrentGetPutNoRace(t *testing.T) {
	h := &HTTPHandler{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/account-linking-config", nil)
			req.Header.Set("X-Scopes", "platform:admin")
			w := httptest.NewRecorder()
			h.handleAccountLinkingConfig(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("get: %d", w.Code)
			}
		}()
		go func(n int) {
			defer wg.Done()
			body := `{"auto_link":true,"link_by":"email","max_links":` + itoa(n+1) + `}`
			req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/account-linking-config", http.NoBody)
			req.Header.Set("X-Scopes", "platform:admin")
			req.Header.Set("Content-Type", "application/json")
			req.Body = io.NopCloser(strings.NewReader(body))
			w := httptest.NewRecorder()
			h.handleAccountLinkingConfig(w, req)
		}(i)
	}
	wg.Wait()
}

func TestDeprovisioningConfig_ConcurrentGetPutNoRace(t *testing.T) {
	h := &HTTPHandler{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/deprovisioning-config", nil)
			req.Header.Set("X-Scopes", "platform:admin")
			w := httptest.NewRecorder()
			h.handleDeprovisioningConfig(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("get: %d", w.Code)
			}
		}()
		go func(n int) {
			defer wg.Done()
			body := `{"workflow_steps":["notify"],"grace_period_days":` + itoa(n) + `,"dry_run":true}`
			req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/deprovisioning-config", io.NopCloser(strings.NewReader(body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.handleDeprovisioningConfig(w, req)
		}(i)
	}
	wg.Wait()
}
