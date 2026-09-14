package httpserver

// (#649 R51) GET must return VALUE copies (expired entries lazily flipped
// under the full lock, not mutated under RLock).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBreakGlass_ListConcurrentSafe(t *testing.T) {
	breakGlassMu.Lock()
	breakGlassStore = map[string]*BreakGlassAccess{}
	breakGlassMu.Unlock()
	// create via POST
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/break-glass",
		strings.NewReader(`{"requester":"admin","reason":"pin","duration_minutes":30}`))
	req.Header.Set("X-Tenant-ID", "t1")
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	(&HTTPServer{}).handleBreakGlass(w, req)
	if w.Code != http.StatusCreated && w.Code != http.StatusBadRequest {
		t.Fatalf("create, got %d: %s", w.Code, w.Body.String())
	}
	// hammer GET concurrently; with pointer escape + RLock mutation this
	// is the race the detector catches (run with -race).
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodGet, "/api/v1/policy/break-glass", nil)
			r.Header.Set("X-Tenant-ID", "t1")
			rr := httptest.NewRecorder()
			(&HTTPServer{}).handleBreakGlass(rr, r)
			var out map[string]json.RawMessage
			_ = json.Unmarshal(rr.Body.Bytes(), &out)
		}()
	}
	wg.Wait()
}
