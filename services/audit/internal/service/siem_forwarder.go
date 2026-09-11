package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

type SIEMType string

const (
	SIEMSplunk  SIEMType = "splunk"
	SIEMQRadar  SIEMType = "qradar"
	SIEMElastic SIEMType = "elastic"
	SIEMSyslog  SIEMType = "syslog"
)

type SIEMDestination struct {
	Name      string   `json:"name"`
	Type      SIEMType `json:"type"`
	URL       string   `json:"url"`
	AuthToken string   `json:"auth_token"`
	BatchSize int      `json:"batch_size"`
	Enabled   bool     `json:"enabled"`
}

type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half-open"
)

type SIEMForwarder struct {
	mu            sync.RWMutex
	destinations  map[string]*SIEMDestination
	circuitStates map[string]CircuitState
	failCounts    map[string]int
	client        *http.Client
	stats         map[string]*ForwardStats
}

type ForwardStats struct {
	Forwarded int `json:"forwarded"`
	Failed    int `json:"failed"`
	Retried   int `json:"retried"`
}

// ssrfSafeDialContext blocks connections to private/loopback/link-local IPs.
// In test mode (GGID_ENV=test), localhost is allowed for integration tests.
func ssrfSafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, err
	}
	testMode := os.Getenv("GGID_ENV") == "test"
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			if testMode && ip.IsLoopback() {
				continue // allow localhost in tests
			}
			return nil, fmt.Errorf("SSRF blocked: %s resolves to private IP %s", host, ip)
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

func NewSIEMForwarder() *SIEMForwarder {
	return &SIEMForwarder{
		destinations:  make(map[string]*SIEMDestination),
		circuitStates: make(map[string]CircuitState),
		failCounts:    make(map[string]int),
		stats:         make(map[string]*ForwardStats),
		client: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
				DialContext:     ssrfSafeDialContext,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// SetCAPool configures the forwarder to use a custom CA certificate pool
// for TLS connections to SIEM destinations. This allows connecting to SIEM
// servers that use self-signed or private CA certificates.
// swapClient replaces the shared client WHOLESALE under the lock instead
// of mutating the live client/Transport. (#497 R285) mutators wrote
// f.client.Transport and TLSClientConfig in place while unlocked reader
// paths (ForwardEvent -> forwardWithRetry, health checks) were mid-flight
// on the same client - a data race plus net/http's "Transport must not be
// modified after first use". In-flight readers keep the old (immutable
// from their view) client; new calls pick up the swap.
func (f *SIEMForwarder) swapClient(tc *tls.Config) {
	old, ok := f.client.Transport.(*http.Transport)
	nt := &http.Transport{
		DialContext: ssrfSafeDialContext,
	}
	if ok {
		nt = old.Clone()
	}
	nt.TLSClientConfig = tc
	nc := *f.client // shallow copy: Timeout, CheckRedirect shared read-only
	nc.Transport = nt
	f.client = &nc
}

// httpClient returns the current client snapshot under the read lock.
func (f *SIEMForwarder) httpClient() *http.Client {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.client
}

func (f *SIEMForwarder) SetCAPool(pool *x509.CertPool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swapClient(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
	})
}

// SetTLSConfig configures custom TLS settings for SIEM connections.
// This is the production equivalent of the test-only TLSConfig struct.
func (f *SIEMForwarder) SetTLSConfig(enabled bool, clientCert, clientKey, caCert []byte, serverName string, insecureSkipVerify bool) error {
	// SECURITY: InsecureSkipVerify must NEVER be true in production.
	if insecureSkipVerify && os.Getenv("GGID_ENV") != "test" {
		return fmt.Errorf("InsecureSkipVerify is not allowed in production")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	tc := &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: insecureSkipVerify,
		MinVersion:         tls.VersionTLS12,
	}

	// mTLS: load client cert
	if len(clientCert) > 0 && len(clientKey) > 0 {
		cert, err := tls.X509KeyPair(clientCert, clientKey)
		if err != nil {
			return fmt.Errorf("load client cert: %w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}

	// CA verification
	if len(caCert) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return fmt.Errorf("failed to parse CA cert")
		}
		tc.RootCAs = pool
	}

	f.swapClient(tc)

	return nil
}

func (f *SIEMForwarder) AddDestination(dest SIEMDestination) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.destinations[dest.Name] = &dest
	f.circuitStates[dest.Name] = CircuitClosed
	f.failCounts[dest.Name] = 0
	f.stats[dest.Name] = &ForwardStats{}
}

func (f *SIEMForwarder) ForwardEvent(event []byte, destName string) error {
	f.mu.Lock()
	dest, ok := f.destinations[destName]
	if !ok || !dest.Enabled {
		f.mu.Unlock()
		return fmt.Errorf("destination not found or disabled")
	}
	state := f.circuitStates[destName]
	if state == CircuitOpen {
		f.mu.Unlock()
		return fmt.Errorf("circuit breaker open for %s", destName)
	}
	f.mu.Unlock()

	return f.forwardWithRetry(destName, dest, event, 3)
}

func (f *SIEMForwarder) BatchForward(events [][]byte, destName string) error {
	f.mu.Lock()
	dest, ok := f.destinations[destName]
	if !ok || !dest.Enabled {
		f.mu.Unlock()
		return fmt.Errorf("destination not found or disabled")
	}
	f.mu.Unlock()

	batchSize := dest.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	for i := 0; i < len(events); i += batchSize {
		end := i + batchSize
		if end > len(events) {
			end = len(events)
		}
		for _, evt := range events[i:end] {
			if err := f.forwardWithRetry(destName, dest, evt, 2); err != nil {
				continue // skip failed events in batch
			}
		}
	}
	return nil
}

func (f *SIEMForwarder) forwardWithRetry(destName string, dest *SIEMDestination, payload []byte, maxRetries int) error {
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second
			time.Sleep(backoff)
			f.mu.Lock()
			f.stats[destName].Retried++
			f.mu.Unlock()
		}
		req, err := http.NewRequest(http.MethodPost, dest.URL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if dest.AuthToken != "" {
			req.Header.Set("Authorization", "Bearer "+dest.AuthToken)
		}
		resp, err := f.httpClient().Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			f.mu.Lock()
			f.stats[destName].Forwarded++
			f.failCounts[destName] = 0
			f.circuitStates[destName] = CircuitClosed
			f.mu.Unlock()
			return nil
		}
		lastErr = fmt.Errorf("SIEM returned %d", resp.StatusCode)
	}

	f.mu.Lock()
	f.failCounts[destName]++
	f.stats[destName].Failed++
	if f.failCounts[destName] >= 5 {
		f.circuitStates[destName] = CircuitOpen
	}
	f.mu.Unlock()
	return lastErr
}

func (f *SIEMForwarder) HealthCheck(destName string) bool {
	f.mu.RLock()
	dest, ok := f.destinations[destName]
	f.mu.RUnlock()
	if !ok {
		return false
	}
	resp, err := f.httpClient().Get(dest.URL + "/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 400
}

func (f *SIEMForwarder) GetStats(destName string) *ForwardStats {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.stats[destName]
}
