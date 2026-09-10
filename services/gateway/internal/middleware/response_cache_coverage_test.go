package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// --- ResponseCache.get with expired entry ---

func TestResponseCache_GetExpiredEntry(t *testing.T) {
	rc := NewResponseCache(DefaultResponseCacheConfig())
	// Manually insert an expired entry
	key := "GET|/api/v1/data||tenant1"
	rc.put(key, &rcCachedResponse{
		status:    200,
		body:      []byte("old data"),
		cachedAt:  time.Now().Add(-2 * time.Minute),
		expiresAt: time.Now().Add(-1 * time.Minute), // already expired
		etag:      "abc123",
	})

	result := rc.get(key)
	if result != nil {
		t.Error("expired entry should return nil")
	}
}

func TestResponseCache_GetValidEntry(t *testing.T) {
	rc := NewResponseCache(DefaultResponseCacheConfig())
	key := "GET|/api/v1/data||tenant1"
	rc.put(key, &rcCachedResponse{
		status:    200,
		body:      []byte("data"),
		cachedAt:  time.Now(),
		expiresAt: time.Now().Add(30 * time.Second),
		etag:      "abc123",
	})

	result := rc.get(key)
	if result == nil {
		t.Error("valid entry should not return nil")
	}
	if result.etag != "abc123" {
		t.Errorf("etag = %q", result.etag)
	}
}

// --- ResponseCache.cleanup ---

func TestResponseCache_CleanupRemovesExpired(t *testing.T) {
	// Create cache with very short TTL for fast cleanup
	cfg := ResponseCacheConfig{
		TTL:            50 * time.Millisecond,
		MaxBodySize:    64 * 1024,
		EnabledMethods: map[string]bool{http.MethodGet: true},
	}
	rc := NewResponseCache(cfg)

	// Insert entries with short expiry
	rc.put("key1", &rcCachedResponse{
		status:    200,
		body:      []byte("data1"),
		expiresAt: time.Now().Add(30 * time.Millisecond),
	})
	rc.put("key2", &rcCachedResponse{
		status:    200,
		body:      []byte("data2"),
		expiresAt: time.Now().Add(30 * time.Millisecond),
	})

	// Wait for expiry + cleanup tick
	time.Sleep(200 * time.Millisecond)

	// Both should have been cleaned up
	rc.mu.RLock()
	count := len(rc.cache)
	rc.mu.RUnlock()

	if count > 0 {
		t.Errorf("expected 0 entries after cleanup, got %d", count)
	}
}

// --- rcCaptureWriter.Header() ---

// (#481(G) R272) the capture writer is fully buffered now: Header()
// returns the writer's OWN map (no clone of the recorder's); handler-set
// headers land there and flush() copies them to the real writer.
func TestRcCaptureWriter_Header_OwnMap(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Custom", "value1")

	cw := &rcCaptureWriter{
		ResponseWriter: rec,
		status:         200,
	}

	h1 := cw.Header()
	if h1.Get("X-Custom") != "" {
		t.Errorf("Header() must NOT inherit recorder headers (buffered), got %q", h1.Get("X-Custom"))
	}
	h1.Set("X-Handler", "set")
	if cw.Header().Get("X-Handler") != "set" {
		t.Error("Header() must return the same stored map")
	}

	// flush copies handler headers (+ extras) to the real writer.
	rec.Header().Set("X-Custom", "value1")
	cw.flush(rec, map[string]string{"X-Extra": "e"})
	if rec.Header().Get("X-Handler") != "set" || rec.Header().Get("X-Extra") != "e" {
		t.Error("flush must copy handler + extra headers")
	}
}

func TestRcCaptureWriter_WriteHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &rcCaptureWriter{
		ResponseWriter: rec,
		status:         200,
	}
	cw.WriteHeader(201)
	if cw.status != 201 {
		t.Errorf("status = %d", cw.status)
	}
	// Buffered: the real writer is untouched until flush.
	if rec.Code != 200 {
		t.Errorf("recorder code before flush = %d, want 200", rec.Code)
	}
	rec.Header().Set("X-Custom", "v")
	cw.flush(rec, nil)
	if rec.Code != 201 {
		t.Errorf("recorder code after flush = %d, want 201", rec.Code)
	}
}

func TestRcCaptureWriter_Write(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &rcCaptureWriter{
		ResponseWriter: rec,
	}
	n, err := cw.Write([]byte("hello world"))
	if err != nil {
		t.Fatal(err)
	}
	if n != 11 {
		t.Errorf("wrote %d bytes", n)
	}
	if string(cw.body) != "hello world" {
		t.Errorf("captured body = %q", cw.body)
	}
	// Buffered: nothing hits the real writer until flush.
	if rec.Body.String() != "" {
		t.Errorf("response body before flush = %q", rec.Body.String())
	}
	rec.Header().Set("X-Custom", "v")
	cw.flush(rec, nil)
	if rec.Body.String() != "hello world" {
		t.Errorf("response body after flush = %q", rec.Body.String())
	}
	if rec.Code != 200 { // implicit 200
		t.Errorf("implicit status = %d, want 200", rec.Code)
	}
}

// --- ResponseCache Middleware edge cases ---

func TestResponseCache_Middleware_PostNotCached(t *testing.T) {
	rc := NewResponseCache(DefaultResponseCacheConfig())
	callCount := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(200)
		w.Write([]byte("post result"))
	})

	handler := rc.Middleware(next)

	// POST should not be cached
	req1 := httptest.NewRequest("POST", "/api/v1/data", nil)
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)

	req2 := httptest.NewRequest("POST", "/api/v1/data", nil)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)

	if callCount != 2 {
		t.Errorf("POST should not be cached, expected 2 calls, got %d", callCount)
	}
}

func TestResponseCache_Middleware_LargeBodyNotCached(t *testing.T) {
	cfg := DefaultResponseCacheConfig()
	cfg.MaxBodySize = 10 // very small limit
	rc := NewResponseCache(cfg)

	callCount := 0
	largeBody := make([]byte, 100)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(200)
		w.Write(largeBody)
	})

	handler := rc.Middleware(next)

	// Large response should not be cached
	req1 := httptest.NewRequest("GET", "/api/v1/large", nil)
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)

	req2 := httptest.NewRequest("GET", "/api/v1/large", nil)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)

	if callCount != 2 {
		t.Errorf("large response should not be cached, expected 2 calls, got %d", callCount)
	}
}

func TestResponseCache_Middleware_OldCacheEntry(t *testing.T) {
	// Test that an old (non-ETag-able) cached entry is still served
	rc := NewResponseCache(DefaultResponseCacheConfig())

	callCount := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(200)
		w.Write([]byte("data"))
	})

	handler := rc.Middleware(next)

	// First request - should be cached
	req1 := httptest.NewRequest("GET", "/api/v1/data", nil)
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)

	// Second request - should be served from cache
	req2 := httptest.NewRequest("GET", "/api/v1/data", nil)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)

	if callCount != 1 {
		t.Errorf("second request should be served from cache, expected 1 call, got %d", callCount)
	}
	if w2.Header().Get("X-Cache") != "HIT" {
		t.Errorf("expected X-Cache: HIT, got %q", w2.Header().Get("X-Cache"))
	}
}

func TestResponseCache_Invalidate_ByPrefix(t *testing.T) {
	rc := NewResponseCache(DefaultResponseCacheConfig())

	rc.put("GET|/api/v1/users/list|", &rcCachedResponse{status: 200, expiresAt: time.Now().Add(time.Hour)})
	rc.put("GET|/api/v1/users/get|", &rcCachedResponse{status: 200, expiresAt: time.Now().Add(time.Hour)})
	rc.put("GET|/api/v1/roles/list|", &rcCachedResponse{status: 200, expiresAt: time.Now().Add(time.Hour)})

	// Invalidate all /api/v1/users entries
	rc.Invalidate("GET|/api/v1/users/")

	rc.mu.RLock()
	count := len(rc.cache)
	rc.mu.RUnlock()

	if count != 1 {
		t.Errorf("expected 1 entry remaining, got %d", count)
	}
}

func TestResponseCache_ConcurrentAccess(t *testing.T) {
	rc := NewResponseCache(DefaultResponseCacheConfig())
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte("concurrent data"))
	})

	handler := rc.Middleware(next)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := fmt.Sprintf("/api/v1/data/%d", i)
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
		}(i)
	}
	wg.Wait()
}
