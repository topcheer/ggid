package middleware

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// RequestCoalescer deduplicates concurrent identical GET requests.
// When multiple requests arrive for the same URL while one is in-flight,
// they wait for the first response and share the result.
type RequestCoalescer struct {
	done       chan struct{}
	doneOnce   sync.Once // prevents double-close panic
	mu         sync.Mutex
	inflight   map[string]*coalescedCall
	ttl        time.Duration // how long to cache successful responses
	cache      map[string]*cachedResponse
	maxEntries int // prevent memory exhaustion via unbounded cache growth
}

type coalescedCall struct {
	done   chan struct{}
	status int
	body   []byte
	header http.Header
	err    error
}

type cachedResponse struct {
	status  int
	body    []byte
	header  http.Header
	expires time.Time
}

const defaultCoalesceMaxEntries = 10000

// NewRequestCoalescer creates a coalescer with the given cache TTL.
func NewRequestCoalescer(ttl time.Duration) *RequestCoalescer {
	rc := &RequestCoalescer{
		inflight:   make(map[string]*coalescedCall),
		cache:      make(map[string]*cachedResponse),
		ttl:        ttl,
		done:       make(chan struct{}),
		maxEntries: defaultCoalesceMaxEntries,
	}
	if ttl > 0 {
		go rc.cleanupLoop()
	}
	return rc
}

// cacheResponse stores a successful response, evicting a random entry if the
// cache is at capacity to prevent unbounded memory growth.
func (rc *RequestCoalescer) cacheResponse(key string, status int, body []byte, header http.Header) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.cache) >= rc.maxEntries {
		for k := range rc.cache {
			delete(rc.cache, k)
			break
		}
	}
	rc.cache[key] = &cachedResponse{
		status:  status,
		body:    body,
		header:  header,
		expires: time.Now().Add(rc.ttl),
	}
}

// StopCleanup terminates the background cleanup goroutine.
func (rc *RequestCoalescer) StopCleanup() {
	rc.doneOnce.Do(func() {
		close(rc.done)
	})
}

func (rc *RequestCoalescer) cleanupLoop() {
	ticker := time.NewTicker(rc.ttl)
	defer ticker.Stop()
	for {
		select {
		case <-rc.done:
			return
		case <-ticker.C:
			// (#464 R61) per-tick recover (was: no recover at all).
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("request coalescer cleanup panic (tick skipped)", "error", r)
					}
				}()
				rc.mu.Lock()
				now := time.Now()
				for k, v := range rc.cache {
					if now.After(v.expires) {
						delete(rc.cache, k)
					}
				}
				rc.mu.Unlock()
			}()
		}
	}
}

// coalesceKey builds a cache key from method, path, query, tenant ID, and user ID.
// SECURITY: tenant ID + user ID must be included to prevent cross-user data leakage
// where two users requesting the same path would share a coalesced response.
func coalesceKey(method, path, query, tenantID, userID string) string {
	return tenantID + ":" + userID + ":" + method + " " + path + "?" + query
}

// CoalesceMiddleware deduplicates concurrent identical GET requests.
// Only GET requests are coalesced; other methods pass through.
// POST/PUT/PATCH requests with an Idempotency-Key header are also coalesced.
func CoalesceMiddleware(rc *RequestCoalescer) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only coalesce safe GET requests or POST with idempotency key
			// SECURITY (#681 R63): tenant/user from JWT-verified context ONLY -
			// never fall back to forgeable X-Tenant-ID/X-User-ID headers
			// (canon cache.go cacheKey; sa-18 F2).
			tenantID := ""
			userID := ""
			if tc, err := ggidtenant.FromContext(r.Context()); err == nil && tc.TenantID != uuid.Nil {
				tenantID = tc.TenantID.String()
			}
			if ctxUID, ok := r.Context().Value(UserIDKey).(string); ok && ctxUID != "" {
				userID = ctxUID
			}
			var key string
			if r.Method == http.MethodGet {
				key = coalesceKey(r.Method, r.URL.Path, r.URL.RawQuery, tenantID, userID)
			} else if idemKey := r.Header.Get("Idempotency-Key"); idemKey != "" {
				key = coalesceKey(r.Method, r.URL.Path, "", tenantID, userID) + "&idem=" + idemKey
			} else {
				next.ServeHTTP(w, r)
				return
			}

			// Check cache first
			rc.mu.Lock()
			if cached, ok := rc.cache[key]; ok && time.Now().Before(cached.expires) {
				rc.mu.Unlock()
				copyResponse(w, cached.status, cached.body, cached.header)
				return
			}

			// Check if there's already an in-flight request for this key
			if call, ok := rc.inflight[key]; ok {
				rc.mu.Unlock()
				// Wait for the in-flight call to complete
				<-call.done
				copyResponse(w, call.status, call.body, call.header)
				return
			}

			// Create a new coalesced call
			call := &coalescedCall{
				done:   make(chan struct{}),
				header: make(http.Header),
			}
			rc.inflight[key] = call
			rc.mu.Unlock()

			// SECURITY: Ensure close(done) always executes even if the
			// handler panics, preventing permanent goroutine blockage.
			defer func() {
				close(call.done)
				rc.mu.Lock()
				delete(rc.inflight, key)
				rc.mu.Unlock()
			}()

			// Execute the request
			sr := &coalesceRecorder{ResponseWriter: w, status: http.StatusOK, header: call.header}
			next.ServeHTTP(sr, r)

			call.status = sr.status
			call.body = sr.body.Bytes()

			// Cache successful responses
			if rc.ttl > 0 && sr.status >= 200 && sr.status < 300 {
				rc.cacheResponse(key, sr.status, call.body, call.header)
			}
		})
	}
}

func copyResponse(w http.ResponseWriter, status int, body []byte, header http.Header) {
	for k, v := range header {
		w.Header()[k] = v
	}
	w.WriteHeader(status)
	w.Write(body)
}

// coalesceRecorder captures the response for coalescing.
type coalesceRecorder struct {
	http.ResponseWriter
	status int
	header http.Header
	body   bytes.Buffer
}

func (c *coalesceRecorder) Header() http.Header {
	if c.header != nil {
		return c.header
	}
	if c.ResponseWriter != nil {
		return c.ResponseWriter.Header()
	}
	c.header = http.Header{}
	return c.header
}

func (c *coalesceRecorder) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *coalesceRecorder) Write(b []byte) (int, error) {
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}

// Ensure io is imported
var _ = io.Discard
