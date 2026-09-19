package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TimeoutConfig defines per-route timeout settings.
type TimeoutConfig struct {
	Default      time.Duration            // default timeout for all routes (e.g. 30s)
	RouteConfigs map[string]time.Duration // per-route overrides keyed by path prefix
}

// DefaultTimeoutConfig returns a config with 30s default timeout.
func DefaultTimeoutConfig() *TimeoutConfig {
	return &TimeoutConfig{
		Default: 30 * time.Second,
		RouteConfigs: map[string]time.Duration{
			"/api/v1/auth/verify":   10 * time.Second,
			"/api/v1/auth/register": 15 * time.Second,
			"/api/v1/audit":         60 * time.Second,
		},
	}
}

// timeoutResponseWriter captures whether headers were already written.
type timeoutResponseWriter struct {
	http.ResponseWriter
	mu        sync.Mutex
	timedOut  bool
	headerSet bool
	// requestID captured at wrap time so writeTimeout can correlate the
	// 504 with the request (#460 R256 sa-161) without touching r under
	// the timeout lock.
	requestID string
}

func (w *timeoutResponseWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return
	}
	w.headerSet = true
	w.ResponseWriter.WriteHeader(code)
}

// writeTimeout emits the 504 on the real writer under the SAME lock that
// serializes WriteHeader (#R199 sa-172 P2, fixed R202): the timeout branch
// used to release mu and then read headerSet unlocked - a handler that
// concurrently passed the timedOut check could set headerSet while the
// branch read a stale false, producing a double WriteHeader on the
// underlying writer plus a textbook data race.
func (w *timeoutResponseWriter) writeTimeout(timeout time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.headerSet || w.timedOut {
		return // handler already committed a status (or we already fired)
	}
	w.timedOut = true
	// (#460 R256 sa-161) nested envelope; request_id correlates the
	// timeout with the request. Single Write under the sa-172 lock kept.
	body, _ := json.Marshal(ErrorResponse{Error: ErrorBody{
		Code:      "gateway_timeout",
		Message:   "request exceeded timeout",
		RequestID: w.requestID,
	}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Timeout", timeout.String())
	// (#931 R49) bound the 504 write itself: a client that stops reading
	// (full receive buffer) used to block this Write forever, pinning the
	// outer handler, the connection, and both goroutines with no server
	// deadline to bail us out (WriteTimeout is deliberately absent for the
	// SSE routes). A 2s write deadline + Connection: close lets net/http
	// tear the connection down, which also unblocks the inner handler's
	// body read.
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Second))
	w.ResponseWriter.WriteHeader(http.StatusGatewayTimeout)
	_, _ = w.ResponseWriter.Write(body)
}

func (w *timeoutResponseWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return 0, nil
	}
	// (#178 R71) a Write implies the implicit header snapshot happened -
	// without this, a handler that never calls WriteHeader scored
	// headerSet=false and the timeout branch appended the 504 JSON onto a
	// partial implicit-200 body.
	w.headerSet = true
	return w.ResponseWriter.Write(b)
}

// (#178 R71) Flush/Unwrap forwarding: ReverseProxy flushes SSE
// (text/event-stream) through http.NewResponseController, which only
// walks EXPLICIT Flush/Unwrap methods - without these the oauth
// token-events stream sat in net/http's bufio and was severed at the 30s
// default timeout mid-heartbeat.
func (w *timeoutResponseWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return
	}
	w.headerSet = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *timeoutResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// TimeoutMiddleware returns middleware that enforces per-route request timeouts.
// On timeout, it returns 504 Gateway Timeout with a JSON error body and cancels
// the upstream context.
func TimeoutMiddleware(cfg *TimeoutConfig) func(http.Handler) http.Handler {
	if cfg == nil {
		cfg = DefaultTimeoutConfig()
	}
	if cfg.Default <= 0 {
		cfg.Default = 30 * time.Second
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Determine timeout for this route
			timeout := cfg.Default
			for prefix, dur := range cfg.RouteConfigs {
				if len(r.URL.Path) >= len(prefix) && r.URL.Path[:len(prefix)] == prefix {
					timeout = dur
					break
				}
			}

			// Skip timeout for health checks, well-known discovery, WebSocket
			// upgrades, and SSE streams. (R154, sa-4/5) An absolute deadline
			// severs every long-lived event stream at the default 30s: the
			// oauth token-events stream (30s heartbeat) and the audit
			// threat-feed were cleanly terminated mid-heartbeat on every
			// cycle - R71 fixed only the buffering half (Flush forwarding),
			// the deadline itself still applied. SSE requests carry
			// Accept: text/event-stream; skip them like WS upgrades.
			if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/.well-known/") || isWebSocketUpgrade(r) || isKnownSSEStreamRoute(r) {
				next.ServeHTTP(w, r)
				return
			}

			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			requestID, _ := r.Context().Value(RequestIDContextKey{}).(string)
			tw := &timeoutResponseWriter{ResponseWriter: w, requestID: requestID}

			done := make(chan struct{})
			// (#155 R62) Panics from the handler goroutine used to be
			// recovered-then-logged here, after which the middleware
			// returned WITHOUT writing any status - net/http then sent an
			// implicit empty 200 OK, so a mid-request panic on a mutating
			// endpoint was treated as success by clients (and logged as 200).
			// The outer PanicRecovery middleware (500 envelope + request_id)
			// was unreachable across the goroutine boundary. stdlib
			// net/http timeoutHandler's panicChan pattern: forward the panic
			// to the parent goroutine and re-panic there so PanicRecovery
			// handles it (including http.ErrAbortHandler, whose contract is
			// to abort the connection, not fabricate a 200).
			panicCh := make(chan any, 1)
			go func() {
				defer close(done)
				defer func() {
					if p := recover(); p != nil {
						select {
						case panicCh <- p:
						default:
						}
					}
				}()
				next.ServeHTTP(tw, r.WithContext(ctx))
			}()

			select {
			case p := <-panicCh:
				panic(p) // outer PanicRecovery writes the 500 envelope
			case <-done:
				// Request completed normally - but double-check in case the
				// panic signal raced the close (both channels ready).
				select {
				case p := <-panicCh:
					panic(p)
				default:
				}
			case <-ctx.Done():
				tw.writeTimeout(timeout) // locked check-and-emit (#R202)
			}
		})
	}
}

// sseStreamRoutes are the known long-lived SSE endpoints (#469 leg d).
// The previous Accept-header heuristic was client-controllable: ANY GET
// could skip the gateway deadline by sending `Accept: text/event-stream`
// (e.g. heavy export endpoints). Route membership is the honest predicate
// for the TIMEOUT exemption specifically; gzip.go keeps the header hint
// (skipping compression is benign, skipping deadlines is not).
var sseStreamRoutes = []string{
	"/api/v1/audit/stream",
	"/api/v1/audit/threat-feed/stream",
	"/api/v1/threat-feed/stream", // gateway pre-rewrite form
	"/api/v1/auth/sessions/stream",
	"/api/v1/oauth/token-events/stream",
}

// isKnownSSEStreamRoute reports whether this is one of the known SSE stream
// routes (long-lived response; an absolute request deadline would sever it).
func isKnownSSEStreamRoute(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	for _, p := range sseStreamRoutes {
		if r.URL.Path == p {
			return true
		}
	}
	return false
}

// isEventStreamRequest reports whether the client asked for an SSE stream
// (client hint; used by gzip.go to skip compression - unlike the deadline
// exemption above, honoring the hint here is harmless).
func isEventStreamRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// isWebSocketUpgrade checks if the request is a WebSocket upgrade.
func isWebSocketUpgrade(r *http.Request) bool {
	// (#178 R71) delegate to the strict RFC 6455 predicate - the previous
	// local fallback (Connection: Upgrade + ANY non-empty Upgrade value)
	// let benign header pairs like 'Upgrade: h2c' skip the timeout.
	return IsWebSocketRequest(r)
}

// GetTimeoutForRoute returns the timeout duration for a given path.
func (cfg *TimeoutConfig) GetTimeoutForRoute(path string) time.Duration {
	for prefix, dur := range cfg.RouteConfigs {
		if len(path) >= len(prefix) && path[:len(prefix)] == prefix {
			return dur
		}
	}
	return cfg.Default
}
