// Package middleware implements HTTP middleware for the API Gateway.
package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// StructuredLogger is a JSON structured logger for HTTP requests.
// It outputs one JSON object per log line, suitable for ingestion by
// log aggregation systems (ELK, Loki, Datadog, etc.).
type StructuredLogger struct {
	logger  *log.Logger
	service string
	// access, when set, also keeps every request in the request log file.
	access *AccessLog
}

// AttachAccessLog makes the logger write each request to the request log file
// as well as to stderr. A nil log leaves the logger as it was.
func (sl *StructuredLogger) AttachAccessLog(a *AccessLog) {
	if sl != nil {
		sl.access = a
	}
}

// NewStructuredLogger creates a structured logger writing to stderr.
func NewStructuredLogger(service string) *StructuredLogger {
	return &StructuredLogger{
		logger:  log.New(os.Stderr, "", 0), // no prefix, no flags — raw JSON
		service: service,
	}
}

// LogRecord is a single structured log entry.
type LogRecord struct {
	Timestamp  string `json:"timestamp"`
	Level      string `json:"level"`
	Service    string `json:"service"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	Size       int    `json:"size"`
	Duration   string `json:"duration"`
	RequestID  string `json:"request_id,omitempty"`
	TenantID   string `json:"tenant_id,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	RemoteAddr string `json:"remote_addr,omitempty"`
	Message    string `json:"message,omitempty"`
}

// PanicRecord is a structured panic recovery log entry.
type PanicRecord struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Service   string `json:"service"`
	Message   string `json:"message"`
	Panic     string `json:"panic"`
	Stack     string `json:"stack"`
	RequestID string `json:"request_id,omitempty"`
	Method    string `json:"method"`
	Path      string `json:"path"`
}

// Emit writes a log record as JSON to the underlying logger.
func (sl *StructuredLogger) Emit(rec any) {
	if sl == nil || sl.logger == nil {
		return
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	sl.logger.Println(string(data))
}

// requestMetaKey is the context key for the per-request identity holder.
type requestMetaKeyType struct{}

var requestMetaKey requestMetaKeyType

// RequestMeta (#384 R189 sa-137/sa-138) is a mutable identity holder the
// RequestLogger injects BEFORE calling next. Go contexts are one-way: every
// inner middleware's r.WithContext enrichment never propagates back up to
// the logger's captured request, so user_id/tenant_id were empty on 100%
// of gateway access logs. Inner middlewares now also note their identity
// into this shared pointer (JWTAuth, TenantResolver, APIKey auth), and the
// logger reads it after next returns.
type RequestMeta struct {
	mu     sync.Mutex
	userID string
	tenant string
}

// note records non-empty values only (empty args are no-ops).
func (m *RequestMeta) note(userID, tenant string) {
	if userID == "" && tenant == "" {
		return
	}
	m.mu.Lock()
	if userID != "" {
		m.userID = userID
	}
	if tenant != "" {
		m.tenant = tenant
	}
	m.mu.Unlock()
}

// noteRequestIdentity lets any inner middleware annotate the request's
// RequestMeta if present; absent holder (tests, non-gateway chains) is a no-op.
func noteRequestIdentity(r *http.Request, userID, tenant string) {
	if m, _ := r.Context().Value(requestMetaKey).(*RequestMeta); m != nil {
		m.note(userID, tenant)
	}
}

// RequestLogger is structured logging middleware that replaces the basic
// log.Printf-based Logging middleware.  It outputs one JSON line per request.
func RequestLogger(sl *StructuredLogger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			// (#384) inject the identity holder so inner middlewares can
			// annotate what the one-way context cannot carry back up.
			meta := &RequestMeta{}
			r = r.WithContext(context.WithValue(r.Context(), requestMetaKey, meta))
			sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sr, r)

			requestID, _ := r.Context().Value(RequestIDKey).(string)
			tenantID := meta.tenant
			userID := meta.userID

			rec := LogRecord{
				Timestamp:  start.UTC().Format(time.RFC3339Nano),
				Level:      levelFromStatus(sr.status),
				Service:    sl.service,
				Method:     r.Method,
				Path:       r.URL.Path,
				Status:     sr.status,
				Size:       sr.size,
				Duration:   time.Since(start).String(),
				RequestID:  requestID,
				TenantID:   tenantID,
				UserID:     userID,
				RemoteAddr: r.RemoteAddr,
			}
			sl.Emit(rec)
			// The same request for the request log file, with the rest of what is known about it.
			sl.access.Write(newAccessRecord(sl.service, r, sr, start, requestID, tenantID, userID))
		})
	}
}

// levelFromStatus maps HTTP status codes to log levels.
func levelFromStatus(status int) string {
	switch {
	case status >= 500:
		return "error"
	case status >= 400:
		return "warn"
	default:
		return "info"
	}
}

// PanicRecovery is middleware that catches panics from downstream handlers,
// logs a structured panic record, and returns a clean 500 response.
// Without this, a panic would crash the entire gateway process.
func PanicRecovery(sl *StructuredLogger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// (#178 R71) headersSent guard (pkg/middleware got this in the
			// R41 fix; this copy had drifted): a mid-stream panic (SSE, exports
			// - TimeoutMiddleware deliberately re-panics forwarded panics)
			// used to append the 500 JSON envelope INTO the partial body.
			rw := &recoverWriter{ResponseWriter: w}
			defer func() {
				if rv := recover(); rv != nil {
					requestID, _ := r.Context().Value(RequestIDKey).(string)
					svcName := ""
					if sl != nil {
						svcName = sl.service
					}
					panicRec := PanicRecord{
						Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
						Level:     "error",
						Service:   svcName,
						Message:   "panic recovered",
						Panic:     fmt.Sprintf("%v", rv),
						Stack:     string(debug.Stack()),
						RequestID: requestID,
						Method:    r.Method,
						Path:      r.URL.Path,
					}
					if sl != nil {
						sl.Emit(panicRec)
					}
					if rw.headersSent {
						// Headers/body already streamed - writing the 500 here would
						// only corrupt the partial response further; the panic record
						// above is the operator's signal.
						return
					}
					// (#460 R256 sa-161) flat shape -> WriteError family; the
					// request_id is the same one extracted above (context key).
					WriteError(w, r, http.StatusInternalServerError, "internal", "internal server error")
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// recoverWriter records whether any bytes have already gone to the wire.
// (#178 R71) Flush/Unwrap are forwarded so SSE/streaming paths are not
// broken by the wrap (same lesson as timeoutResponseWriter).
type recoverWriter struct {
	http.ResponseWriter
	headersSent bool
}

func (w *recoverWriter) WriteHeader(code int) {
	w.headersSent = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *recoverWriter) Write(b []byte) (int, error) {
	w.headersSent = true
	return w.ResponseWriter.Write(b)
}

func (w *recoverWriter) Flush() {
	w.headersSent = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *recoverWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// RequestIDEnsure is like RequestID but guaranteed to produce a non-empty ID.
// It's useful for the PanicRecovery middleware to always have a request ID.
func RequestIDEnsure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			requestID = uuid.New().String()
		}
		if !strings.Contains(w.Header().Get("X-Request-ID"), requestID) {
			w.Header().Set("X-Request-ID", requestID)
		}
		ctx := context.WithValue(r.Context(), RequestIDKey, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
