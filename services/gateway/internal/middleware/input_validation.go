package middleware

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// InputValidationConfig controls which endpoints get input validation.
type InputValidationConfig struct {
	Enabled     bool
	ExemptPaths map[string]bool
	MaxBodySize int64 // bytes
}

var (
	sqliPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)'\s*OR\s*1\s*=\s*1`),
		regexp.MustCompile(`(?i)'\s*OR\s*'1'='1`),
		regexp.MustCompile(`(?i)UNION\s+SELECT`),
		regexp.MustCompile(`(?i);\s*DROP\s+TABLE`),
		regexp.MustCompile(`(?i);\s*DELETE\s+FROM`),
		regexp.MustCompile(`(?i)INSERT\s+INTO.*VALUES`),
		regexp.MustCompile(`(?i)EXEC\s*\(`),
		regexp.MustCompile(`(?i)xp_cmdshell`),
		regexp.MustCompile(`(?i)WAITFOR\s+DELAY`),
	}
	xssPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)<script[^>]*>`),
		regexp.MustCompile(`(?i)</script>`),
		regexp.MustCompile(`(?i)javascript:`),
		regexp.MustCompile(`(?i)onerror\s*=`),
		regexp.MustCompile(`(?i)onload\s*=`),
		regexp.MustCompile(`(?i)onclick\s*=`),
		regexp.MustCompile(`(?i)<iframe`),
		regexp.MustCompile(`(?i)<object`),
		regexp.MustCompile(`(?i)<embed`),
	}
	defaultValidationConfig = InputValidationConfig{
		Enabled: true,
		ExemptPaths: map[string]bool{
			"/api/v1/audit/pii-scan": true, // needs raw input
			"/api/v1/crypto/fields":  true, // may contain encoded data
			"/api/v1/dlp/scan":       true, // DLP scanner needs raw input
			"/graphql":               true, // GraphQL has its own validation
		},
		MaxBodySize: 10 * 1024 * 1024, // 10MB
	}
	validationConfigMu sync.RWMutex
)

// SetInputValidationConfig updates the global validation config.
func SetInputValidationConfig(cfg InputValidationConfig) {
	validationConfigMu.Lock()
	defer validationConfigMu.Unlock()
	defaultValidationConfig = cfg
}

// GetInputValidationConfig returns a copy of the global validation config.
// (#162 R65) lets the router seed MaxBodySize from the configured gateway
// limit instead of leaving the hardcoded 10MB default diverged.
func GetInputValidationConfig() InputValidationConfig {
	validationConfigMu.RLock()
	defer validationConfigMu.RUnlock()
	return defaultValidationConfig
}

// DetectMaliciousInput checks a string for SQLi/XSS patterns.
// Returns (pattern type, matched pattern) if detected, ("", "") if clean.
func DetectMaliciousInput(input string) (string, string) {
	for _, p := range sqliPatterns {
		if p.MatchString(input) {
			return "sql_injection", p.String()
		}
	}
	for _, p := range xssPatterns {
		if p.MatchString(input) {
			return "xss", p.String()
		}
	}
	return "", ""
}

// InputValidationMiddleware validates request body for SQLi/XSS patterns.
func InputValidationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		validationConfigMu.RLock()
		cfg := defaultValidationConfig
		validationConfigMu.RUnlock()

		if !cfg.Enabled || cfg.ExemptPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}

		// Check query params.
		for key, values := range r.URL.Query() {
			for _, val := range values {
				if typ, pattern := DetectMaliciousInput(val); typ != "" {
					rejectInput(w, r, typ, pattern, key)
					return
				}
			}
		}

		// Check request body (for POST/PUT/PATCH with JSON).
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				// (#154 R62) The old gate was `r.ContentLength < cfg.MaxBodySize`
				// which (a) allowed a chunked body (ContentLength == -1) through
				// to an UNBOUNDED io.ReadAll before any auth or body-limit layer
				// ran = pre-auth memory DoS, and (b) silently SKIPPED the scan
				// for ContentLength >= MaxBodySize, letting an exactly-at-limit
				// body reach services unscanned. Now every JSON body is read
				// through a MaxBytesReader cap and scanned; oversized bodies get
				// an honest 413 instead of a scan-free pass-through.
				cappedBody := http.MaxBytesReader(w, r.Body, cfg.MaxBodySize)
				body, err := io.ReadAll(cappedBody)
				if err != nil {
					// (#408 R210) MaxBytesReader overflow surfaces as
					// "http: request body too large" - report 413; other
					// read errors also abort the request, so the honest
					// uniform-envelope response is 413 via WriteError (the
					// old http.Error wrote a JSON string as text/plain and
					// made the error field polymorphic across the chain).
					WriteError(w, r, http.StatusRequestEntityTooLarge, "invalid_argument", "request body too large")
					return
				}
				r.Body.Close()

				// Scan body content for patterns.
				bodyStr := string(body)
				if typ, pattern := DetectMaliciousInput(bodyStr); typ != "" {
					rejectInput(w, r, typ, pattern, "body")
					return
				}

				// Restore body for downstream handlers.
				r.Body = io.NopCloser(strings.NewReader(bodyStr))
				r.ContentLength = int64(len(body))
			}
		}

		next.ServeHTTP(w, r)
	})
}

func rejectInput(w http.ResponseWriter, r *http.Request, typ, pattern, field string) {
	// (#408 R210) use the chain-wide WriteError envelope: the old flat
	// {"error":"<string>"} shape made the error field polymorphic
	// (string here, object everywhere else) and the fixed pseudo
	// request_id broke error correlation.
	WriteError(w, r, http.StatusBadRequest, "INVALID_ARGUMENT",
		fmt.Sprintf("malicious input detected (%s in %s)", typ, field))
}
