package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#53 R254 coverage gap, identified by sa-151) RouteBodySizeMiddleware had
// no dedicated test (only incidental references in error_pages_test.go).
// Mirrors the TestMaxBodySize_* pattern from bodysize_test.go.

func TestRouteBodySizeMiddleware_PerRouteLimit(t *testing.T) {
	cfg := NewRouteBodySizeConfig()
	h := RouteBodySizeMiddleware(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			// MaxBytesReader surfaces as *http.MaxBytesError on over-limit.
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	// /api/v1/auth/verify carries a 1KB limit: 2KB must trip it.
	req := httptest.NewRequest("POST", "/api/v1/auth/verify", strings.NewReader(strings.Repeat("x", 2048)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-limit verify body: got %d, want 413", w.Code)
	}

	// Under-limit passes.
	req2 := httptest.NewRequest("POST", "/api/v1/auth/verify", strings.NewReader(strings.Repeat("x", 512)))
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("under-limit verify body: got %d, want 200", w2.Code)
	}
}

func TestRouteBodySizeMiddleware_ZeroLimitDoesNotWrap(t *testing.T) {
	// /api/v1/audit is 0 = unlimited: the middleware must NOT wrap the body
	// (a wrap at 0 would reject every request).
	cfg := NewRouteBodySizeConfig()
	h := RouteBodySizeMiddleware(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("unlimited route must read freely: %v", err)
		}
		if len(n) != 4096 {
			t.Fatalf("read %d bytes, want 4096", len(n))
		}
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("POST", "/api/v1/audit/events", strings.NewReader(strings.Repeat("x", 4096)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unlimited route: got %d, want 200", w.Code)
	}
}

func TestRouteBodySizeConfig_GetLimitPrefixes(t *testing.T) {
	cfg := NewRouteBodySizeConfig()
	cases := []struct {
		path string
		want int64
	}{
		{"/api/v1/auth/verify", 1 * 1024},
		{"/api/v1/auth/verify/mfa", 1 * 1024}, // prefix match extends
		{"/api/v1/auth/register", 2 * 1024},
		{"/api/v1/audit/events/search", 0},  // unlimited prefix
		{"/api/v1/users", 10 * 1024 * 1024}, // falls to Default
	}
	for _, c := range cases {
		if got := cfg.GetLimit(c.path); got != c.want {
			t.Errorf("GetLimit(%q) = %d, want %d", c.path, got, c.want)
		}
	}
}
