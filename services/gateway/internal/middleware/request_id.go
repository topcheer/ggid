package middleware

import (
	"context"
	"net/http"
)

// RequestIDContextKey is the context key for request IDs.
type RequestIDContextKey struct{}

// RequestIDMiddleware ensures every request has an X-Request-ID header.
// If missing, a new UUID is generated. The ID is stored in context and
// added to the response headers.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// (#554 E6 R318) this second copy used to echo the raw header;
		// aligned to the package sanitize rule (test-only callers today -
		// deletion is blocked by an in-flight dirty test file).
		requestID := sanitizeRequestID(r.Header.Get("X-Request-ID"))
		w.Header().Set("X-Request-ID", requestID)
		ctx := context.WithValue(r.Context(), RequestIDContextKey{}, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID extracts the request ID from an HTTP context.
// (#488 R277) two request-ID key types coexist in this package: the mounted
// writer (middleware.go RequestIDMiddleware) stores under
// RequestIDKey contextKey("request_id"), while this file's family uses
// RequestIDContextKey struct{}. Readers on the wrong key always got "".
// Read BOTH - struct key first (legacy WithRequestID), then the mounted
// writer's key - so timeout/error_writer/rbac correlation IDs resolve.
func GetRequestID(ctx context.Context) string {
	if v, ok := ctx.Value(RequestIDContextKey{}).(string); ok && v != "" {
		return v
	}
	if v, ok := ctx.Value(RequestIDKey).(string); ok && v != "" {
		return v
	}
	return ""
}

// WithRequestID sets a request ID in context.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, RequestIDContextKey{}, id)
}
