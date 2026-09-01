package middleware

import (
	"context"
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

func (w *timeoutResponseWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return 0, nil
	}
	return w.ResponseWriter.Write(b)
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

			// Skip timeout for health checks, well-known discovery, and WebSocket upgrades
			if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/.well-known/") || isWebSocketUpgrade(r) {
				next.ServeHTTP(w, r)
				return
			}

			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			tw := &timeoutResponseWriter{ResponseWriter: w}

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
				tw.mu.Lock()
				tw.timedOut = true
				tw.mu.Unlock()

				if !tw.headerSet {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Request-Timeout", timeout.String())
					w.WriteHeader(http.StatusGatewayTimeout)
					w.Write([]byte(`{"error":"gateway_timeout","message":"request exceeded timeout","timeout":"` + timeout.String() + `"}`))
				}
			}
		})
	}
}

// isWebSocketUpgrade checks if the request is a WebSocket upgrade.
func isWebSocketUpgrade(r *http.Request) bool {
	// (sa-146 residual, landed R59) header values are case-insensitive
	// (RFC 7230/6455) - wsproxy.go already uses EqualFold; align here so
	// an 'Upgrade: WebSocket' connection skips the HTTP timeout the same
	// way it passes the proxy check.
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		(strings.EqualFold(r.Header.Get("Connection"), "Upgrade") && r.Header.Get("Upgrade") != "")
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
