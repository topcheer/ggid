package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestIsListEndpoint(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/api/v1/users", true},
		{"/api/v1/roles", true},
		{"/api/v1/oauth/clients", true},
		{"/api/v1/policies", true},
		{"/api/v1/sessions", true},
		{"/api/v1/audit/events", true},
		// Not list endpoints
		{"/api/v1/users/550e8400-e29b-41d4-a716-446655440000", false},
		{"/api/v1/auth/verify", false}, // login doesn't end with plural
		{"/api/v1/metrics", false},     // excluded
		{"/api/v1/stats", false},       // excluded
		{"/healthz", false},            // not /api/v1/
		{"/api/v1/user", false},        // singular
	}
	for _, tt := range tests {
		got := isListEndpoint(tt.path)
		if got != tt.want {
			t.Errorf("isListEndpoint(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestSplitURLPath(t *testing.T) {
	tests := []struct {
		path string
		want []string
	}{
		{"/api/v1/users", []string{"api", "v1", "users"}},
		{"/api/v1/oauth/clients", []string{"api", "v1", "oauth", "clients"}},
		{"/", []string{}},
		{"", []string{}},
	}
	for _, tt := range tests {
		got := splitURLPath(tt.path)
		if len(got) != len(tt.want) {
			t.Errorf("splitPath(%q) = %v, want %v", tt.path, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("splitPath(%q)[%d] = %q, want %q", tt.path, i, got[i], tt.want[i])
			}
		}
	}
}

func TestAuthHashLong_Deterministic(t *testing.T) {
	// Same input → same hash
	h1 := authHashLong("Bearer abc123")
	h2 := authHashLong("Bearer abc123")
	if h1 != h2 {
		t.Errorf("fnv1aShort not deterministic: %s vs %s", h1, h2)
	}
	// Different input → different hash
	h3 := authHashLong("Bearer xyz789")
	if h1 == h3 {
		t.Error("fnv1aShort collision for different inputs")
	}
	// Empty → "anon"
	if authHashLong("") != "anon" {
		t.Errorf("authHashLong('') = %q, want 'anon'", authHashLong(""))
	}
	// Length is 16 hex chars (SHA-256 truncated to 64 bits, R145)
	if len(h1) != 16 {
		t.Errorf("authHashLong length = %d, want 16", len(h1))
	}
}

func TestListCacheMiddleware_NonGetBypasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	})
	handler := ListCacheMiddleware(nil, DefaultListCacheConfig())(next)

	// nil rdb = pass-through wrapper, but should still call next
	req := httptest.NewRequest("POST", "/api/v1/users", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !called {
		t.Error("POST should bypass cache and call handler")
	}
}

func TestListCacheMiddleware_NonListEndpointBypasses(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	handler := ListCacheMiddleware(nil, DefaultListCacheConfig())(next)

	// Non-list endpoint with GET
	req := httptest.NewRequest("GET", "/api/v1/auth/verify", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	// nil rdb means handler = next (pass-through), should still work
	if rr.Code != 200 {
		t.Errorf("non-list GET: want 200, got %d", rr.Code)
	}
}

func TestListCacheConfig_Defaults(t *testing.T) {
	cfg := DefaultListCacheConfig()
	if cfg.TTL != 30*time.Second {
		t.Errorf("TTL: want 30s, got %v", cfg.TTL)
	}
	if cfg.MaxBodySize != 256*1024 {
		t.Errorf("MaxBodySize: want 256KB, got %d", cfg.MaxBodySize)
	}
}

func TestListCacheKey_TenantIsolation(t *testing.T) {
	req1 := httptest.NewRequest("GET", "/api/v1/users", nil)
	req1.Header.Set("X-Tenant-ID", "tenant-A")
	req1.Header.Set("Authorization", "Bearer token-A")

	req2 := httptest.NewRequest("GET", "/api/v1/users", nil)
	req2.Header.Set("X-Tenant-ID", "tenant-B")
	req2.Header.Set("Authorization", "Bearer token-B")

	k1 := listCacheKey(req1)
	k2 := listCacheKey(req2)

	if k1 == k2 {
		t.Error("different tenants should have different cache keys")
	}
}

// (#53-adjacent R145) regression: the per-user discriminator in the list
// cache key must not collide across distinct tokens at realistic scale -
// the old 32-bit FNV hit ~50% collision probability at 65k tokens.
func TestAuthHashLong_CollisionResistance(t *testing.T) {
	seen := make(map[string]string, 20000)
	for i := 0; i < 20000; i++ {
		tok := "Bearer token-" + strconv.Itoa(i)
		h := authHashLong(tok)
		if prev, dup := seen[h]; dup {
			t.Fatalf("collision at %d tokens: %q vs %q -> %s", i, prev, tok, h)
		}
		seen[h] = tok
	}
	// Length sanity: 16 hex chars (64 bits), not the old 8.
	if len(authHashLong("Bearer abc")) != 16 {
		t.Fatal("expected 16-hex-char digest")
	}
	if authHashLong("") != "anon" {
		t.Fatal("empty header must stay 'anon'")
	}
}
