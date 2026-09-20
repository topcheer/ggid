package httpserver

// (#994 R71) REST-layer defense copy of the role-key charset gate: the
// http handler must reject whitespace-bearing keys with an honest 400
// before reaching the service layer.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateRole_WhitespaceKey_400_r994(t *testing.T) {
	mux := http.NewServeMux()
	(&HTTPServer{}).RegisterRoutes(mux)
	for _, key := range []string{"editor platform:admin", "auditor\\ttenant:admin", "editor "} {
		body := strings.NewReader(`{"name":"Lookalike","key":"` + key + `"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/roles", body)
		req.Header.Set("X-Scopes", "platform:admin")
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("key %q: got %d want 400 (#994) body=%q", key, rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "role key must contain") {
			t.Fatalf("key %q: body should cite the charset gate, got %q", key, rr.Body.String())
		}
	}
}
