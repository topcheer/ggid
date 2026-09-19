// Package middleware provides per-tenant API usage metering.
// Records request count, latency, and status per tenant for billing/analytics.
// Uses async batch inserts to PostgreSQL to minimize latency impact.
package middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	ggmw "github.com/ggid/ggid/pkg/middleware"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// MeteringConfig controls the behavior of the API metering middleware.
type MeteringConfig struct {
	// FlushInterval is how often to batch-insert usage records (default 30s).
	FlushInterval time.Duration
	// MaxBufferSize is the max records buffered before an early flush (default 500).
	MaxBufferSize int
	// ExcludePaths are path prefixes to skip (e.g. /healthz, /metrics).
	ExcludePaths []string
	// AuditURL is the audit service URL for HTTP flush. If empty, falls back to DB.
	AuditURL string
}

// DefaultMeteringConfig returns sensible defaults.
func DefaultMeteringConfig() MeteringConfig {
	return MeteringConfig{
		FlushInterval: 30 * time.Second,
		MaxBufferSize: 500,
		ExcludePaths:  []string{"/healthz", "/metrics", "/ready", "/livez"},
		AuditURL:      os.Getenv("GGID_AUDIT_URL"),
	}
}

// usageRecord captures a single API call's metering data.
type usageRecord struct {
	TenantID  string  `json:"tenant_id"`
	Method    string  `json:"method"`
	Path      string  `json:"path"`
	Status    int     `json:"status"`
	Duration  float64 `json:"duration_ms"`
	Timestamp int64   `json:"timestamp_unix"`
}

// usageAggregator buffers records and flushes async to the audit service.
type usageAggregator struct {
	mu       sync.Mutex
	buffer   []usageRecord
	config   MeteringConfig
	client   *http.Client
	stopCh   chan struct{}
	flushSem chan struct{} // bounded semaphore (cap=1) to prevent goroutine explosion
}

// APIMetering creates a middleware that records per-tenant API usage.
// dbURL is the PostgreSQL connection string (currently used to derive audit URL).
// config controls batching behavior.
//
// Uses a package-level singleton aggregator so the flush goroutine persists
// across requests (ServeHTTP is called per-request, so creating a new
// aggregator each time would cause the flush loop to be GC'd before firing).
var (
	meteringAggOnce sync.Once
	meteringAgg     *usageAggregator
)

func APIMetering(dbURL string, config MeteringConfig) func(http.Handler) http.Handler {
	meteringAggOnce.Do(func() {
		meteringAgg = &usageAggregator{
			buffer:   make([]usageRecord, 0, config.MaxBufferSize),
			config:   config,
			client:   &http.Client{Timeout: 10 * time.Second},
			stopCh:   make(chan struct{}),
			flushSem: make(chan struct{}, 1), // cap=1: at most one concurrent flush
		}
		go meteringAgg.flushLoop()
		slog.Info("[metering] initialized", "audit_url", config.AuditURL, "flush_interval", config.FlushInterval, "buffer_size", config.MaxBufferSize)
	})
	agg := meteringAgg

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip excluded paths
			for _, p := range config.ExcludePaths {
				if strings.HasPrefix(r.URL.Path, p) {
					next.ServeHTTP(w, r)
					return
				}
			}

			start := time.Now()
			ww := &usageStatusWriter{ResponseWriter: w, status: 200}
			next.ServeHTTP(ww, r)
			duration := time.Since(start).Seconds() * 1000

			tenantID := tenantIDFromRequest(r)

			agg.record(usageRecord{
				TenantID:  tenantID,
				Method:    r.Method,
				Path:      normalizeMeteredPath(r.URL.Path), // (#922 R46) route template, not per-id path
				Status:    ww.status,
				Duration:  duration,
				Timestamp: start.Unix(),
			})
		})
	}
}

func (a *usageAggregator) record(r usageRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.buffer = append(a.buffer, r)
	if len(a.buffer) >= a.config.MaxBufferSize {
		// Bounded goroutine — prevents OOM from thousands of flush goroutines
		// under burst load. Uses non-blocking select to skip if already flushing.
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("[metering] flush panic recovered", "panic", r)
				}
			}()
			select {
			case a.flushSem <- struct{}{}:
				defer func() { <-a.flushSem }()
				a.flush()
			default:
				// flush already in progress — skip this trigger
			}
		}()
	}
}

func (a *usageAggregator) flushLoop() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("[metering] flushLoop panic recovered", "panic", r)
			// Single restart attempt; if it panics again, the goroutine dies
			// to prevent infinite restart loops.
			go a.flushLoopNoRestart()
		}
	}()
	if a.config.FlushInterval == 0 {
		a.config.FlushInterval = 30 * time.Second
	}
	ticker := time.NewTicker(a.config.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.flush()
		case <-a.stopCh:
			a.flush()
			return
		}
	}
}

// flushLoopNoRestart runs flush loop without auto-restart on panic.
func (a *usageAggregator) flushLoopNoRestart() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("[metering] flushLoop second panic — giving up", "panic", r)
		}
	}()
	if a.config.FlushInterval == 0 {
		a.config.FlushInterval = 30 * time.Second
	}
	ticker := time.NewTicker(a.config.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.flush()
		case <-a.stopCh:
			a.flush()
			return
		}
	}
}

func (a *usageAggregator) flush() {
	a.mu.Lock()
	if len(a.buffer) == 0 {
		a.mu.Unlock()
		return
	}
	batch := a.buffer
	a.buffer = make([]usageRecord, 0, a.config.MaxBufferSize)
	a.mu.Unlock()

	if a.config.AuditURL == "" {
		// No audit URL configured — silently drop (logged once)
		slog.Warn("[metering] flushed records (no audit URL, dropped)", "count", len(batch))
		return
	}

	payload, err := json.Marshal(map[string]interface{}{
		"type":   "api_usage",
		"events": batch,
	})
	if err != nil {
		slog.Error("[metering] marshal error", "error", err)
		return
	}

	url := fmt.Sprintf("%s/api/v1/audit/usage", a.config.AuditURL)
	req, err := http.NewRequest("POST", url, io.NopCloser(bytes.NewReader(payload)))
	if err != nil {
		slog.Error("[metering] request error", "error", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Service", "gateway-metering")
	// (#142 R58) audit requires an HMAC on the usage ingest; the bare
	// service header was forgeable by any network peer with the port.
	// (#170 R68) identity split from the (now removed) relay signing: the
	// flusher must NOT share an identity with gateway-relayed client
	// traffic, or every proxied request would pass internal-only gates.
	if secret, _ := ggmw.LoadInternalSecrets(); len(secret) > 0 {
		ggmw.SignInternalRequest(req, "gateway-metering", secret)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		slog.Error("[metering] flush error", "error", err, "batch_size", len(batch))
		a.requeue(batch)
		return
	}
	defer resp.Body.Close()
	// (#146 R62-accounting) the audit ingest deliberately answers 503 so
	// the gateway can re-buffer - but this flush used to read success from
	// the mere absence of a transport error: any 4xx/5xx (audit DB hiccup,
	// restart, auth skew) silently dropped the whole batch. Billing/quota
	// rows must survive transient ingest failures.
	if resp.StatusCode >= 400 {
		slog.Error("[metering] flush rejected", "status", resp.StatusCode, "batch_size", len(batch))
		a.requeue(batch)
	}
}

// requeue puts an undelivered batch back at the front of the buffer,
// bounded by MaxBufferSize. On overflow the trim keeps the front (the
// undelivered batch = oldest records) and drops the newest tail - a
// bounded metering drop under sustained outage, never a block.
func (a *usageAggregator) requeue(batch []usageRecord) {
	a.mu.Lock()
	merged := append(batch, a.buffer...)
	if max := a.config.MaxBufferSize; max > 0 && len(merged) > max {
		merged = merged[:max]
	}
	a.buffer = merged
	a.mu.Unlock()
}

// tenantIDFromRequest extracts the tenant ID from the VERIFIED auth context
// only (TenantIDKey, written by JWTAuth middleware.go:392 and API-key auth
// apikey.go:55). (#347 R162) The old version read a metering-private context
// key whose only setter had zero callers (dead) and then fell back to the
// raw, unauthenticated X-Tenant-ID header - and APIMetering ran OUTSIDE the
// auth chain, so every usage record (401s included) was keyed by whatever
// tenant the unauthenticated caller named: zero-credential cross-tenant
// usage/billing analytics poisoning. The middleware is now wired inside
// buildAuthChain (after JWTAuth, R51 wrap-order pattern), so the verified
// key is populated; unauthenticated traffic attributes to "anonymous".
func tenantIDFromRequest(r *http.Request) string {
	if id, ok := TenantIDFromRequest(r); ok {
		return id
	}
	return "anonymous"
}

type usageStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *usageStatusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *usageStatusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap (#386 R192) same Hijack-chain hardening as the other wrappers - the
// metering writer sits on API paths that could proxy upgrades too.
func (w *usageStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// normalizeMeteredPath (#922 R46) collapses per-resource identifier segments
// to a route template so GROUP BY path aggregates by endpoint instead of by
// instance: /api/v1/users/<uuid> was nearly unique per row, degrading the
// Top-Endpoints dashboard into count=1 noise while bloating the aggregation
// hash table. UUIDs, long hex tokens, and numeric ids are replaced with {id}.
func normalizeMeteredPath(p string) string {
	segments := strings.Split(p, "/")
	for i, seg := range segments {
		if isIDSegment(seg) {
			segments[i] = "{id}"
		}
	}
	return strings.Join(segments, "/")
}

// isIDSegment reports whether a path segment looks like a resource id rather
// than a route literal: 32/36-char hex/UUID shapes, hex tokens >= 16 chars,
// or pure-numeric ids.
func isIDSegment(seg string) bool {
	if seg == "" {
		return false
	}
	if isAllDigits(seg) {
		return true
	}
	// strip canonical UUID dashes and test hex length 32 or 36-char form
	compact := strings.ReplaceAll(seg, "-", "")
	if len(compact) >= 16 && isAllHex(compact) {
		return true
	}
	return false
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isAllHex(s string) bool {
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return len(s) > 0
}
