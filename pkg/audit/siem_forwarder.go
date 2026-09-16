package audit

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

// SIEMProvider identifies the SIEM destination type.
type SIEMProvider string

const (
	SIEMProviderSplunk        SIEMProvider = "splunk"
	SIEMProviderDatadog       SIEMProvider = "datadog"
	SIEMProviderElasticsearch SIEMProvider = "elasticsearch"
	SIEMProviderGeneric       SIEMProvider = "generic"
)

// SIEMConfig configures the SIEM forwarder.
type SIEMConfig struct {
	Provider      SIEMProvider
	Endpoint      string        // HEC URL, Datadog API endpoint, Elasticsearch _bulk URL
	APIKey        string        // Splunk HEC token, Datadog API key, Elasticsearch auth
	IndexName     string        // Splunk index, Datadog service name, Elasticsearch index
	BatchSize     int           // events per batch (default: 100)
	FlushInterval time.Duration // how often to flush (default: 5s)
	MaxRetries    int           // retry count on failure (default: 3)
	Timeout       time.Duration // HTTP client timeout (default: 10s)
}

// DefaultSIEMConfig returns a config with sensible defaults.
func DefaultSIEMConfig() SIEMConfig {
	return SIEMConfig{
		Provider:      SIEMProviderGeneric,
		BatchSize:     100,
		FlushInterval: 5 * time.Second,
		MaxRetries:    3,
		Timeout:       10 * time.Second,
	}
}

// SIEMForwarder subscribes to audit events and forwards them to an external SIEM.
// It batches events for efficiency and retries on failure.
type SIEMForwarder struct {
	config SIEMConfig
	client *http.Client
	logger *slog.Logger

	mu     sync.Mutex
	buffer []Event
	stopCh chan struct{}
	// (#779 R503) stopOnce exhausted permanently after the first Stop, so
	// a later Start selected an already-closed stopCh and its flush loop
	// exited immediately - periodic forwarding silently died. A plain
	// stopped flag resets with the channel under mu.
	stopped  bool
	doneCh   chan struct{}
	flushSem chan struct{} // limits concurrent flush goroutines
}

// NewSIEMForwarder creates a new SIEM forwarder.
func NewSIEMForwarder(cfg SIEMConfig) *SIEMForwarder {
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	return &SIEMForwarder{
		config:   cfg,
		client:   &http.Client{Timeout: cfg.Timeout},
		logger:   slog.Default(),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
		flushSem: make(chan struct{}, 1), // max 1 concurrent flush
	}
}

// SetCAPool configures a custom CA certificate pool for TLS connections to the SIEM endpoint.
func (f *SIEMForwarder) SetCAPool(pool *x509.CertPool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.client = &http.Client{
		Timeout: f.config.Timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				MinVersion: tls.VersionTLS12,
			},
		},
	}
}

// Forward adds an event to the buffer for batch forwarding.
func (f *SIEMForwarder) Forward(event Event) {
	f.mu.Lock()
	f.buffer = append(f.buffer, event)
	shouldFlush := len(f.buffer) >= f.config.BatchSize
	f.mu.Unlock()

	// Launch flush OUTSIDE the lock to prevent deadlock
	// (flush() itself acquires f.mu).
	// Bounded by semaphore to prevent unbounded goroutine creation.
	if shouldFlush {
		go func() {
			acquired := false
			defer func() {
				if r := recover(); r != nil {
					f.logger.Error("SIEM flush panic", "error", r)
				}
				if acquired {
					<-f.flushSem
				}
			}()
			select {
			case f.flushSem <- struct{}{}:
				acquired = true
				f.flush()
			default:
				// Skip if a flush is already running
			}
		}()
	}
}

// Start begins the periodic flush goroutine.
// Call Stop() to cleanly shut down.
func (f *SIEMForwarder) Start(ctx context.Context) {
	// (#529 C2 R309) doneCh is created fresh per Start and its close is
	// guarded by a per-cycle sync.Once: Start->Stop->Start (or a double
	// Start) used to close an already-closed channel - panic inside the
	// deferred func, outside any recover, process crash. The channel is
	// captured locally so a later Start never races the earlier cycle's
	// closure.
	done := make(chan struct{})
	var closeOnce sync.Once
	closeDone := func() { closeOnce.Do(func() { close(done) }) }
	f.mu.Lock()
	// (#779 R503) reset the stop signal for a fresh cycle: the previous
	// Stop closed stopCh and no loop is running on it anymore.
	if f.stopped {
		f.stopCh = make(chan struct{})
		f.stopped = false
	}
	f.doneCh = done
	f.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				f.logger.Error("SIEM start goroutine panic — restarting once", "error", r)
				go func() {
					defer func() {
						if r2 := recover(); r2 != nil {
							f.logger.Error("SIEM start second panic — giving up", "error", r2)
						}
						closeDone()
					}()
					f.runFlushLoop(ctx)
				}()
				return
			}
			closeDone()
		}()
		f.runFlushLoop(ctx)
	}()
}

// runFlushLoop runs the periodic flush loop. Extracted from Start for restart.
func (f *SIEMForwarder) runFlushLoop(ctx context.Context) {
	ticker := time.NewTicker(f.config.FlushInterval)
	defer ticker.Stop()

	// (#779 sa-116) capture the stop channel once: re-reading f.stopCh at
	// every select could observe a NEWER channel swapped in by a concurrent
	// Start during the Stop wait window, missing this cycle's close signal.
	f.mu.Lock()
	stopCh := f.stopCh
	f.mu.Unlock()

	for {
		select {
		case <-ticker.C:
			f.flush()
		case <-stopCh:
			f.flush() // final flush
			return
		case <-ctx.Done():
			f.flush()
			return
		}
	}
}

// Stop gracefully shuts down the forwarder, flushing remaining events.
// Safe to call multiple times.
func (f *SIEMForwarder) Stop() {
	// (#779 R503) the channel pair (stopCh, stopped) is owned by mu: double
	// Stop is a no-op, and a Start after Stop swaps in a fresh channel.
	f.mu.Lock()
	if !f.stopped {
		close(f.stopCh)
		f.stopped = true
	}
	f.mu.Unlock()
	// (#529 C2 R309) read the current cycle's channel under the mutex;
	// nil-guard covers a Stop before any Start.
	f.mu.Lock()
	done := f.doneCh
	f.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// flush sends all buffered events to the configured SIEM endpoint.
func (f *SIEMForwarder) flush() {
	f.mu.Lock()
	if len(f.buffer) == 0 {
		f.mu.Unlock()
		return
	}
	batch := f.buffer
	f.buffer = make([]Event, 0, f.config.BatchSize)
	f.mu.Unlock()

	payload, err := f.formatBatch(batch)
	if err != nil {
		f.logger.Error("SIEM forwarder: format batch failed", "error", err, "events", len(batch))
		return
	}

	for attempt := 0; attempt < f.config.MaxRetries; attempt++ {
		if err := f.send(context.Background(), payload); err != nil {
			f.logger.Warn("SIEM forwarder: send failed, retrying",
				"attempt", attempt+1, "error", err)
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		f.logger.Info("SIEM forwarder: batch sent", "events", len(batch), "provider", f.config.Provider)
		return
	}

	f.logger.Error("SIEM forwarder: exhausted retries, dropping batch",
		"events", len(batch), "provider", f.config.Provider)
}

// formatBatch converts events to the provider-specific format.
func (f *SIEMForwarder) formatBatch(events []Event) ([]byte, error) {
	switch f.config.Provider {
	case SIEMProviderSplunk:
		return f.formatSplunk(events)
	case SIEMProviderDatadog:
		return f.formatDatadog(events)
	case SIEMProviderElasticsearch:
		return f.formatElasticsearch(events)
	default:
		return f.formatGeneric(events)
	}
}

// formatSplunk formats events as Splunk HEC JSON lines.
func (f *SIEMForwarder) formatSplunk(events []Event) ([]byte, error) {
	var buf bytes.Buffer
	for _, e := range events {
		entry := map[string]any{
			"time":       e.CreatedAt.Unix(),
			"host":       e.IPAddress,
			"source":     "ggid",
			"sourcetype": "ggid:audit",
			"index":      f.config.IndexName,
			"event":      e,
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// formatDatadog formats events as Datadog Logs API payload.
func (f *SIEMForwarder) formatDatadog(events []Event) ([]byte, error) {
	logs := make([]map[string]any, 0, len(events))
	for _, e := range events {
		logs = append(logs, map[string]any{
			"message":   fmt.Sprintf("%s %s %s", e.Action, e.ResourceType, e.Result),
			"ddsource":  "ggid",
			"service":   f.config.IndexName,
			"timestamp": e.CreatedAt.UnixMilli(),
			"ddtags":    fmt.Sprintf("tenant:%s,actor:%s,result:%s", e.TenantID, e.ActorType, e.Result),
			"audit":     e,
		})
	}
	return json.Marshal(logs)
}

// formatElasticsearch formats events as Elasticsearch bulk index operations.
func (f *SIEMForwarder) formatElasticsearch(events []Event) ([]byte, error) {
	var buf bytes.Buffer
	for _, e := range events {
		// Action line
		action := map[string]any{
			"index": map[string]any{
				"_index": f.config.IndexName,
				"_id":    e.ID.String(),
			},
		}
		actionData, err := json.Marshal(action)
		if err != nil {
			return nil, err
		}
		buf.Write(actionData)
		buf.WriteByte('\n')

		// Source line
		sourceData, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		buf.Write(sourceData)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// formatGeneric formats events as a JSON array.
func (f *SIEMForwarder) formatGeneric(events []Event) ([]byte, error) {
	return json.Marshal(events)
}

// send posts the formatted payload to the SIEM endpoint with provider-specific auth.
func (f *SIEMForwarder) send(ctx context.Context, payload []byte) error {
	// SSRF protection: validate endpoint before sending.
	if err := validateSIEMEndpoint(f.config.Endpoint); err != nil {
		return fmt.Errorf("SIEM endpoint validation: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.config.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	switch f.config.Provider {
	case SIEMProviderSplunk:
		req.Header.Set("Authorization", "Splunk "+f.config.APIKey)
	case SIEMProviderDatadog:
		req.Header.Set("DD-API-KEY", f.config.APIKey)
		req.Header.Set("Content-Type", "application/json")
	case SIEMProviderElasticsearch:
		req.Header.Set("Authorization", "Bearer "+f.config.APIKey)
		req.Header.Set("Content-Type", "application/x-ndjson")
	default:
		req.Header.Set("Authorization", "Bearer "+f.config.APIKey)
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("send to SIEM: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("SIEM returned HTTP %d", resp.StatusCode)
	}

	return nil
}

// validateSIEMEndpoint checks that the SIEM endpoint URL is not pointing
// to localhost or private/internal addresses (SSRF protection).
func validateSIEMEndpoint(endpoint string) error {
	// Skip validation in dev/test mode (e.g., httptest.NewServer uses 127.0.0.1).
	if os.Getenv("GGID_DEV_MODE") == "true" || os.Getenv("GGID_ENV") == "dev" || os.Getenv("GGID_ENV") == "test" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("invalid endpoint URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("SIEM endpoint must use http or https")
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" {
		return fmt.Errorf("SIEM endpoint must not point to localhost")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("SIEM endpoint host could not be resolved: %w", err)
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("SIEM endpoint resolves to internal address %s", ip.String())
		}
	}
	return nil
}
