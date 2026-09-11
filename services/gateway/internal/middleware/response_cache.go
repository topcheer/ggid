package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"log/slog"
)

// ResponseCacheConfig configures the response caching middleware.
type ResponseCacheConfig struct {
	TTL            time.Duration // how long to cache responses
	MaxBodySize    int           // don't cache bodies larger than this (bytes)
	EnabledMethods map[string]bool
}

// DefaultResponseCacheConfig returns sensible defaults.
func DefaultResponseCacheConfig() ResponseCacheConfig {
	return ResponseCacheConfig{
		TTL:         30 * time.Second,
		MaxBodySize: 64 * 1024, // 64KB
		EnabledMethods: map[string]bool{
			http.MethodGet:  true,
			http.MethodHead: true,
		},
	}
}

type rcCachedResponse struct {
	status       int
	headers      http.Header
	body         []byte
	cachedAt     time.Time
	expiresAt    time.Time
	etag         string
	lastModified string
}

// ResponseCache provides an in-memory cache for GET responses.
// Supports ETag and Last-Modified conditional requests (304 Not Modified).
type ResponseCache struct {
	cfg      ResponseCacheConfig
	mu       sync.RWMutex
	cache    map[string]*rcCachedResponse
	done     chan struct{}
	stopOnce sync.Once
}

// NewResponseCache creates a new response cache.
func NewResponseCache(cfg ResponseCacheConfig) *ResponseCache {
	rc := &ResponseCache{
		cfg:   cfg,
		cache: make(map[string]*rcCachedResponse),
		done:  make(chan struct{}),
	}
	go rc.cleanup()
	return rc
}

// StopCleanup terminates the background cleanup goroutine.
func (rc *ResponseCache) StopCleanup() {
	rc.stopOnce.Do(func() { close(rc.done) })
}

// Middleware returns HTTP middleware that caches GET responses.
func (rc *ResponseCache) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only cache enabled methods
		if !rc.cfg.EnabledMethods[r.Method] {
			next.ServeHTTP(w, r)
			return
		}

		// Skip cache-control: no-cache
		if r.Header.Get("Cache-Control") == "no-cache" {
			next.ServeHTTP(w, r)
			return
		}

		// SECURITY: Prefer tenant from JWT-verified context over raw header.
		tenantID := r.Header.Get("X-Tenant-ID")
		if tc, err := ggidtenant.FromContext(r.Context()); err == nil && tc.TenantID != uuid.Nil {
			tenantID = tc.TenantID.String()
		}
		// SECURITY: Prefer user ID from JWT-verified context over raw header
		// to prevent cross-user cache poisoning via forged X-User-ID.
		userID := r.Header.Get("X-User-ID")
		if ctxUID, ok := r.Context().Value(UserIDKey).(string); ok && ctxUID != "" {
			userID = ctxUID
		}
		key := rcCacheKey(r.Method, r.URL.Path, r.URL.RawQuery, tenantID, userID)

		// Check conditional request headers
		if cached := rc.get(key); cached != nil {
			// Check If-None-Match (ETag)
			if etag := r.Header.Get("If-None-Match"); etag != "" && etag == cached.etag {
				w.Header().Set("ETag", cached.etag)
				w.Header().Set("Last-Modified", cached.lastModified)
				w.Header().Set("Cache-Control", "private")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			// Check If-Modified-Since
			if ims := r.Header.Get("If-Modified-Since"); ims != "" && ims == cached.lastModified {
				w.Header().Set("ETag", cached.etag)
				w.Header().Set("Last-Modified", cached.lastModified)
				w.Header().Set("Cache-Control", "private")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			// Serve cached response
			for k, v := range cached.headers {
				for _, val := range v {
					w.Header().Add(k, val)
				}
			}
			w.Header().Set("ETag", cached.etag)
			w.Header().Set("Last-Modified", cached.lastModified)
			w.Header().Set("Cache-Control", "private")
			w.Header().Set("X-Cache", "HIT")
			w.WriteHeader(cached.status)
			w.Write(cached.body)
			return
		}

		// Capture response (buffered - see rcCaptureWriter note).
		cw := &rcCaptureWriter{header: make(http.Header)}
		next.ServeHTTP(cw, r)

		// Only cache successful responses with acceptable body size
		if cw.status >= 200 && cw.status < 300 && len(cw.body) <= rc.cfg.MaxBodySize {
			etag := rcGenerateETag(cw.body)
			lastMod := time.Now().UTC().Format(http.TimeFormat)
			rc.put(key, &rcCachedResponse{
				status:       cw.status,
				headers:      cw.header,
				body:         cw.body,
				cachedAt:     time.Now(),
				expiresAt:    time.Now().Add(rc.cfg.TTL),
				etag:         etag,
				lastModified: lastMod,
			})
			cw.flush(w, map[string]string{
				"ETag":          etag,
				"Last-Modified": lastMod,
				"Cache-Control": "private",
				"X-Cache":       "MISS",
			})
			return
		}
		// Not cacheable: replay captured response unchanged.
		cw.flush(w, nil)
	})
}

func (rc *ResponseCache) get(key string) *rcCachedResponse {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	c, ok := rc.cache[key]
	if !ok {
		return nil
	}
	if time.Now().After(c.expiresAt) {
		return nil
	}
	return c
}

const rcMaxEntries = 10000

func (rc *ResponseCache) put(key string, resp *rcCachedResponse) {
	rc.mu.Lock()
	// SECURITY: Cap cache size to prevent OOM under high cardinality.
	if len(rc.cache) >= rcMaxEntries {
		// Evict oldest entry (random map key -- cleanup goroutine handles TTL-based eviction).
		for k := range rc.cache {
			delete(rc.cache, k)
			break
		}
	}
	rc.cache[key] = resp
	rc.mu.Unlock()
}

// Invalidate removes a cached entry by key pattern.
func (rc *ResponseCache) Invalidate(pathPrefix string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for k := range rc.cache {
		if len(k) > len(pathPrefix) && k[:len(pathPrefix)] == pathPrefix {
			delete(rc.cache, k)
		}
	}
}

// Clear removes all cached entries.
func (rc *ResponseCache) Clear() {
	rc.mu.Lock()
	rc.cache = make(map[string]*rcCachedResponse)
	rc.mu.Unlock()
}

func (rc *ResponseCache) cleanup() {
	ticker := time.NewTicker(rc.cfg.TTL)
	defer ticker.Stop()
	for {
		select {
		case <-rc.done:
			return
		case <-ticker.C:
			// (#464 R258) per-tick recover (was: no recover at all).
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("response cache cleanup panic (tick skipped)", "error", r)
					}
				}()
				rc.mu.Lock()
				now := time.Now()
				for k, v := range rc.cache {
					if now.After(v.expiresAt) {
						delete(rc.cache, k)
					}
				}
				rc.mu.Unlock()
			}()
		}
	}
}

// rcCaptureWriter captures the response body and status for caching.
type rcCaptureWriter struct {
	http.ResponseWriter
	status int
	header http.Header
	body   []byte
}

// Unwrap (#487-family R278 hygiene) lets http.ResponseController reach
// Flush/Hijacker on the underlying writer when this wrapper is mounted -
// without it, streaming routes mounted behind the wrapper lose SSE/WS
// capabilities silently.
func (r *rcCaptureWriter) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// (#481(G) R272) the capture writer used to pass WriteHeader/Write
// straight through - by the time the middleware computed the body-derived
// ETag after next.ServeHTTP, the response was committed and every header
// Set (ETag/Last-Modified/X-Cache/Cache-Control on the MISS path) was a
// silent no-op: first-response clients never got an ETag and the 304
// revalidation branch was unreachable for them. The body was fully
// captured either way, so buffering costs no extra memory - it only
// delays the single final write. NOTE: this middleware is not wired to
// any streaming route (no production mount today - tests only).
func (cw *rcCaptureWriter) WriteHeader(code int) {
	cw.status = code
}

func (cw *rcCaptureWriter) Write(b []byte) (int, error) {
	cw.body = append(cw.body, b...)
	return len(b), nil
}

func (cw *rcCaptureWriter) Header() http.Header {
	if cw.header == nil {
		cw.header = make(http.Header)
	}
	return cw.header
}

// flush buffers to the real ResponseWriter once the handler completed.
func (cw *rcCaptureWriter) flush(w http.ResponseWriter, extra map[string]string) {
	if cw.status == 0 {
		cw.status = http.StatusOK
	}
	for k, v := range cw.header {
		for _, val := range v {
			w.Header().Add(k, val)
		}
	}
	for k, v := range extra {
		w.Header().Set(k, v)
	}
	w.WriteHeader(cw.status)
	w.Write(cw.body)
}

// --- helpers ---

func rcCacheKey(method, path, query, tenantID, userID string) string {
	// SECURITY: Include user ID in cache key to prevent cross-user data leakage.
	// Without this, User B could receive User A's cached response for the same URL.
	return userID + "|" + method + "|" + path + "|" + query + "|" + tenantID
}

func rcGenerateETag(body []byte) string {
	h := sha256.Sum256(body)
	return `"` + hex.EncodeToString(h[:8]) + `"`
}
