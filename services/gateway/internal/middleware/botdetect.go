package middleware

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KnownBotPatterns are User-Agent substrings that identify known crawlers.
var knownBotPatterns = []string{
	"googlebot", "bingbot", "slurp", "duckduckbot",
	"baiduspider", "yandexbot", "facebookexternalhit",
	"twitterbot", "linkedinbot", "whatsapp",
	"applebot", "petalbot", "semrush", "ahrefsbot",
}

// SuspiciousPatterns indicate potential malicious bots.
var suspiciousPatterns = []string{
	"sqlmap", "nikto", "nmap", "masscan", "dirbuster",
	"wpscan", "hydra", "metasploit", "burp",
}

// BotDetect blocks known malicious bots and tags detected crawlers.
func BotDetect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua := strings.ToLower(r.Header.Get("User-Agent"))

		// Block suspicious bots
		for _, pattern := range suspiciousPatterns {
			if strings.Contains(ua, pattern) {
				// (#460 R256 sa-161) -> WriteError family (adds request_id).
				WriteError(w, r, http.StatusForbidden, "bot_detected", "access denied")
				return
			}
		}

		// Tag known crawlers for downstream analytics
		for _, pattern := range knownBotPatterns {
			if strings.Contains(ua, pattern) {
				w.Header().Set("X-Bot-Detected", pattern)
				break
			}
		}

		next.ServeHTTP(w, r)
	})
}

// BehavioralBotDetect uses a sliding window to detect abnormal request rates.
type BehavioralBotDetect struct {
	window    time.Duration
	threshold int
	store     *botRateStore
}

type botRateStore struct {
	mu       sync.Mutex
	buckets  map[string]*botRequestLog
	done     chan struct{}
	doneOnce sync.Once
}

type botRequestLog struct {
	count   int
	expires time.Time
}

// NewBehavioralBotDetect creates a behavioral bot detector.
// threshold = max requests per window per IP before challenge.
func NewBehavioralBotDetect(threshold int, window time.Duration) *BehavioralBotDetect {
	b := &BehavioralBotDetect{
		window:    window,
		threshold: threshold,
		store: &botRateStore{
			buckets: make(map[string]*botRequestLog),
			done:    make(chan struct{}),
		},
	}
	// Start background cleanup to prevent unbounded map growth.
	go b.store.cleanupLoop(window)
	return b
}

// StopCleanup signals the cleanup goroutine to exit.
func (b *BehavioralBotDetect) StopCleanup() {
	b.store.doneOnce.Do(func() { close(b.store.done) })
}

// cleanupLoop periodically removes expired entries from the store.
func (s *botRateStore) cleanupLoop(window time.Duration) {
	ticker := time.NewTicker(window * 2)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// (#464 R61) per-tick recover (was: no recover at all).
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("botdetect store cleanup panic (tick skipped)", "error", r)
					}
				}()
				s.mu.Lock()
				now := time.Now()
				for key, log := range s.buckets {
					if now.After(log.expires) {
						delete(s.buckets, key)
					}
				}
				s.mu.Unlock()
			}()
		case <-s.done:
			return
		}
	}
}

// Middleware tracks per-IP request rates and challenges high-volume IPs.
func (b *BehavioralBotDetect) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := extractClientIP(r)
		if ip == "" {
			next.ServeHTTP(w, r)
			return
		}

		// Check and update bot counter under lock, then release before
		// calling next to avoid serializing all requests.
		allowed := func() bool {
			b.store.mu.Lock()
			defer b.store.mu.Unlock()

			key := "bot:" + ip
			log, exists := b.store.buckets[key]
			now := time.Now()

			if !exists || now.After(log.expires) {
				b.store.buckets[key] = &botRequestLog{count: 1, expires: now.Add(b.window)}
				return true
			}

			log.count++
			if log.count > b.threshold {
				return false
			}

			return true
		}()

		if !allowed {
			slog.Warn("bot detect rejection", "path", r.URL.Path, "remote_addr", r.RemoteAddr) // (#691 R66)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", strconv.Itoa(int(b.window.Seconds())))
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"code":"resource_exhausted","message":"rate limit exceeded — possible bot"}}`))
			return
		}

		next.ServeHTTP(w, r)
	})
}
