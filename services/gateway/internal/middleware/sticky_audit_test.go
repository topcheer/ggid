package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// --- Sticky Session Tests ---

func TestStickyRouter_SingleBackend(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080"},
	})
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sticky", Value: "user1"})
	if got := sr.ResolveBackend(r); got != "http://b1:8080" {
		t.Errorf("expected single backend, got %s", got)
	}
}

func TestStickyRouter_NoBackends(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{Backends: []string{}})
	r := httptest.NewRequest("GET", "/", nil)
	if got := sr.ResolveBackend(r); got != "" {
		t.Errorf("expected empty, got %s", got)
	}
}

func TestStickyRouter_ConsistentRouting(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080", "http://b2:8080", "http://b3:8080"},
		TTL:        5 * time.Minute,
	})
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sticky", Value: "user-abc"})

	first := sr.ResolveBackend(r)
	for i := 0; i < 10; i++ {
		got := sr.ResolveBackend(r)
		if got != first {
			t.Errorf("expected consistent %s, got %s on iter %d", first, got, i)
		}
	}
	if sr.BindingCount() != 1 {
		t.Errorf("expected 1 binding, got %d", sr.BindingCount())
	}
}

func TestStickyRouter_HeaderKey(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		HeaderName: "X-Sticky-Key",
		Backends:   []string{"http://b1:8080", "http://b2:8080"},
	})
	r1 := httptest.NewRequest("GET", "/", nil)
	r1.Header.Set("X-Sticky-Key", "user-x")
	b1 := sr.ResolveBackend(r1)

	r2 := httptest.NewRequest("GET", "/", nil)
	r2.Header.Set("X-Sticky-Key", "user-x")
	b2 := sr.ResolveBackend(r2)

	if b1 != b2 {
		t.Errorf("expected same backend for same key, got %s and %s", b1, b2)
	}
}

func TestStickyRouter_NoKey(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		Backends: []string{"http://b1:8080", "http://b2:8080"},
	})
	r := httptest.NewRequest("GET", "/", nil)
	got := sr.ResolveBackend(r)
	if got != "http://b1:8080" {
		t.Errorf("expected first backend, got %s", got)
	}
}

func TestStickyRouter_TTLExpiry(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080", "http://b2:8080"},
		TTL:        1 * time.Millisecond,
	})
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sticky", Value: "user1"})
	sr.ResolveBackend(r)
	if sr.BindingCount() != 1 {
		t.Fatal("expected 1 binding")
	}
	time.Sleep(5 * time.Millisecond)
	sr.CleanupExpired()
	if sr.BindingCount() != 0 {
		t.Errorf("expected 0 after cleanup, got %d", sr.BindingCount())
	}
}

func TestStickyRouter_SetCookie(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080"},
	})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	sr.SetStickyCookie(w, r)
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected cookie to be set")
	}
	if cookies[0].Name != "sticky" {
		t.Errorf("expected sticky, got %s", cookies[0].Name)
	}
}

func TestStickyRouter_SetCookie_AlreadyHasKey(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080"},
	})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sticky", Value: "existing"})
	sr.SetStickyCookie(w, r)
	if len(w.Result().Cookies()) != 0 {
		t.Error("should not set cookie when one already exists")
	}
}

func TestStickyMiddleware(t *testing.T) {
	sr := NewStickyRouter(&StickySessionConfig{
		CookieName: "sticky",
		Backends:   []string{"http://b1:8080", "http://b2:8080"},
	})
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Header.Get("X-Sticky-Backend") == "" {
			t.Error("expected X-Sticky-Backend header")
		}
	})
	h := StickyMiddleware(sr, next)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sticky", Value: "user1"})
	h.ServeHTTP(w, r)
	if !called {
		t.Error("next handler not called")
	}
}

func TestDefaultStickyConfig(t *testing.T) {
	cfg := DefaultStickyConfig()
	if cfg.CookieName != "ggid_sticky" {
		t.Errorf("expected ggid_sticky, got %s", cfg.CookieName)
	}
	if cfg.TTL != 30*time.Minute {
		t.Errorf("expected 30m, got %v", cfg.TTL)
	}
}

func TestNewStickyRouter_Defaults(t *testing.T) {
	sr := NewStickyRouter(nil)
	if sr.config.CookieName != "ggid_sticky" {
		t.Errorf("expected default cookie name, got %s", sr.config.CookieName)
	}
}

// --- Audit Logging Tests ---
