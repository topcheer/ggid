// Package middleware provides shared HTTP middleware that can be used by any
// service (auth, oauth, identity, etc.) in addition to the gateway.
//
// The gateway has its own comprehensive middleware chain. These shared helpers
// provide the minimum security baseline for services accessed directly.
package middleware

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// responseWriter wraps http.ResponseWriter to capture status code.
type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Flush forwards http.Flusher so SSE/streaming handlers behind this
// middleware keep working: embedding the http.ResponseWriter INTERFACE
// only promotes that interface's own methods - a type assertion to
// http.Flusher on the wrapper fails without explicit forwarding (the
// /token-events SSE endpoint returned a hard 501 until this, #327 R141).
func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the wrapped writer so Hijack can traverse this wrapper
// (#991 R70): coder/websocket's hijacker() walks the Unwrap chain
// (hijack.go: case http.Hijacker / case rwUnwrapper), and every service
// mounts PanicRecovery over its mux - websocket.Accept under the
// production chain (e.g. audit /api/v1/audit/ws) returned "does not
// implement http.Hijacker" until this. panicWriter inherits Unwrap via
// the embedded *responseWriter.
func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// panicWriter tracks whether any bytes or headers were already sent so
// PanicRecovery can decide if writing a 500 is still possible (#144).
type panicWriter struct {
	*responseWriter
	headersSent bool
}

func (w *panicWriter) WriteHeader(code int) {
	w.headersSent = true
	w.responseWriter.WriteHeader(code)
}

func (w *panicWriter) Write(b []byte) (int, error) {
	w.headersSent = true
	return w.responseWriter.Write(b)
}

// Flush forwards http.Flusher (promoted from *responseWriter) and marks
// headers as sent: a flush puts the status line + headers on the wire, so
// a later panic must not attempt a second WriteHeader.
func (w *panicWriter) Flush() {
	w.headersSent = true
	w.responseWriter.Flush()
}

// PanicRecovery recovers from panics and returns 500 (#144 R58): the old
// http.Error shipped a JSON body under Content-Type text/plain, double-
// wrote headers on partially-streamed responses (SSE endpoints flush
// before the panic), and logged without the request ID.
func PanicRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &panicWriter{responseWriter: &responseWriter{ResponseWriter: w}}
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered",
					"panic", rec,
					"request_id", FromContext(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"stack", string(debug.Stack()))
				if rw.headersSent {
					// Headers/body already on the wire (e.g. SSE): the
					// response is unrecoverable - log only.
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":      "internal server error",
					"request_id": FromContext(r.Context()),
				})
			}
		}()
		next.ServeHTTP(rw, r)
	})
}

// SecurityHeaders adds common security headers.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-XSS-Protection", "1; mode=block")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// (#570 E2 R325) twin parity with the gateway SecurityHeaders
		// (security_headers.go:90): X-Forwarded-Proto is client-forgeable,
		// only honor it from private-network (proxy) remotes.
		if r.TLS != nil || (r.Header.Get("X-Forwarded-Proto") == "https" && isPrivateRemoteAddr(r.RemoteAddr)) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// isPrivateRemoteAddr mirrors the gateway isTrustedProxyHost semantics:
// loopback or RFC1918 source only.
func isPrivateRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if host == "::1" || strings.HasPrefix(host, "127.") {
		return true
	}
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		parts := strings.Split(host, ".")
		if len(parts) >= 2 {
			octet, _ := strconv.Atoi(parts[1])
			if octet >= 16 && octet <= 31 {
				return true
			}
		}
	}
	return false
}

// RequestID adds a unique request ID to the context and response header.
// sanitizeRequestID (#484 R274): mirror of the gateway twin - keep a
// client-supplied correlation id only when it is a short printable-ASCII
// token. Raw echo let crafted values flow into response headers/context/
// error envelopes; net/http's write-time validation turns those into
// aborted responses (client-triggerable) instead of sanitized ones.
// SanitizeRequestID is the exported form of sanitizeRequestID (#554 R318):
// raw header echoes in error envelopes (oauth fallback, audit
// writeJSONErrorR, gateway audit events) needed the same clamp without
// going through the mounted middleware chain.
func SanitizeRequestID(id string) string {
	return sanitizeRequestID(id)
}

func sanitizeRequestID(id string) string {
	if len(id) == 0 || len(id) > 128 {
		return uuid.New().String()
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e { // no spaces, no control chars
			return uuid.New().String()
		}
	}
	return id
}

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := sanitizeRequestID(r.Header.Get("X-Request-ID"))
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), requestIDKey{}, id)
		// (R64 sa-128) Propagate the minted id inward via the request header
		// too: RequestID only wrote the response header before, so a nested
		// RequestID (handler-level wrap under a server-level chain, e.g. the
		// auth/identity ServeHTTP pairs) could not see the outer id and
		// minted a second one - response header, inner logs and outer panic
		// envelope then disagreed on the correlation key. Setting it on the
		// derived request makes nesting idempotent: the inner copy reads the
		// same value back. Client-supplied ids round-trip unchanged.
		r2 := r.Clone(ctx)
		r2.Header.Set("X-Request-ID", id)
		next.ServeHTTP(w, r2)
	})
}

type requestIDKey struct{}

// FromContext extracts the request ID from a context.
func FromContext(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey{}).(string); ok {
		return v
	}
	return ""
}

// RequestLogger logs each request with method, path, status, and duration.
func RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &responseWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(wrapped, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, wrapped.status, time.Since(start))
	})
}
