package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Gzip compresses responses for clients that accept gzip encoding.
// It skips already-compressed content types and small responses (<512 bytes).
func Gzip(next http.Handler) http.Handler {
	pool := &sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
			return w
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip gzip for API endpoints and discovery — these must return
		// uncompressed responses with exact Content-Length for HTTP/2 compatibility.
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/oauth/") || strings.HasPrefix(r.URL.Path, "/saml/") || strings.HasPrefix(r.URL.Path, "/.well-known/") {
			next.ServeHTTP(w, r)
			return
		}
		// (#386 R192 sa-145/sa-146) ZTNA-proxied apps live under /app/ - the
		// proxied upstream sets its own Content-Encoding, and wrapping the
		// writer here both breaks SSE flush forwarding (gzipResponseWriter
		// had no Flush) and blocks Hijack for WebSocket upgrades. Also skip
		// protocol upgrades / event streams on ANY path for the same reason.
		if strings.HasPrefix(r.URL.Path, "/app/") || isWebSocketUpgrade(r) || isEventStreamRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}

		gw := &gzipResponseWriter{
			ResponseWriter: w,
			pool:           pool,
		}
		defer gw.Close()

		next.ServeHTTP(gw, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	pool   *sync.Pool
	writer *gzip.Writer
	wrote  bool
}

func (g *gzipResponseWriter) Write(data []byte) (int, error) {
	// Check content type — skip compression for binary/image content
	ct := g.Header().Get("Content-Type")
	if shouldSkipCompression(ct) {
		return g.ResponseWriter.Write(data)
	}

	if !g.wrote {
		g.wrote = true
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Del("Content-Length")
		g.writer = g.pool.Get().(*gzip.Writer)
		g.writer.Reset(g.ResponseWriter)
	}

	return g.writer.Write(data)
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	ct := g.Header().Get("Content-Type")
	if shouldSkipCompression(ct) {
		g.ResponseWriter.WriteHeader(code)
		return
	}
	// Set Content-Encoding BEFORE flushing headers, otherwise the browser
	// receives gzip bytes without knowing to decompress them.
	if !g.wrote {
		g.wrote = true
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Del("Content-Length")
		g.writer = g.pool.Get().(*gzip.Writer)
		g.writer.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Close() {
	if g.writer != nil {
		// (#178 R71) Flush is Z_SYNC_FLUSH only - the CRC32/ISIZE trailer
		// is written exclusively by Close. Skipping it truncated every
		// compressed response mid-stream (curl --compressed: unexpected end
		// of file). Reset(io.Discard) detaches the pooled writer from the
		// now-dead ResponseWriter before returning it to the pool.
		g.writer.Close()
		g.writer.Reset(io.Discard)
		g.pool.Put(g.writer)
	}
}

// Unwrap (#386 R192) lets http.ResponseController reach the underlying
// writer's interfaces (Hijacker for proxied protocol upgrades) through the
// gzip wrapper.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// Flush (#386 R192) forwards flushes for streaming responses that were
// already wrapped before the request-path skips above existed: Z_SYNC_FLUSH
// pushes buffered events to the client, then the underlying Flusher (if any)
// flushes the connection. No-op when compression never engaged.
func (g *gzipResponseWriter) Flush() {
	if g.writer != nil {
		g.writer.Flush() // Z_SYNC_FLUSH: emits buffered data, keeps stream open
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// compressWriter is an alias for gzipResponseWriter for backward compatibility.
type compressWriter = gzipResponseWriter

// GzipBrotli is an alias for Gzip for backward compatibility.
func GzipBrotli(next http.Handler) http.Handler { return Gzip(next) }

// shouldSkipCompression returns true for content types that should not be compressed.
func shouldSkipCompression(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct == "" {
		return false
	}
	skipPrefixes := []string{
		"image/", "video/", "audio/",
		"application/zip", "application/gzip", "application/x-gzip",
		"application/x-brotli", "application/x-bzip2",
		"application/x-7z-compressed", "application/x-rar-compressed",
		"application/pdf", "application/octet-stream",
	}
	for _, prefix := range skipPrefixes {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}
