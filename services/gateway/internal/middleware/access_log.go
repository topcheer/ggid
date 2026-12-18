package middleware

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// The request log file: one JSON line per request, kept for a fixed number of days.
//
// It exists because the container's standard output is rotated away within hours, so
// after an incident there was nothing to look back at. The gateway writes the same
// request it already prints to stderr, with every other field of the request that is
// known at the gateway, into a file on a persistent volume. The file is started anew
// every day (and when it grows past a size), rolled files are compressed, and files
// older than the retention are deleted.
//
// Nothing in a record can be used as a credential: no Authorization or Cookie header,
// no request body, and the values of secret-looking query parameters are replaced.

// AccessLogConfig says where the request log file lives and how long it is kept.
type AccessLogConfig struct {
	Path       string   // the file; empty means there is no request log file
	MaxSizeMB  int      // a file is rolled when it grows past this many megabytes
	MaxAgeDays int      // rolled files older than this many days are deleted
	MaxBackups int      // how many rolled files to keep regardless of age; 0 is no such limit
	Compress   bool     // gzip the rolled files
	SkipPaths  []string // paths that are not written (probes, for instance)
}

// Defaults of the request log file.
const (
	accessLogDefaultMaxSizeMB  = 100
	accessLogDefaultMaxAgeDays = 30

	// Field lengths: a client can send an 8 KB User-Agent, so every free-text
	// field is cut, and one request can never take more than a few KB of the volume.
	accessLogMaxHeader = 512
	accessLogMaxQuery  = 2048
	accessLogCut       = " [cut]"
)

// AccessLogConfigFromEnv reads the request log settings:
//
//	GATEWAY_ACCESS_LOG                 the file; unset means no request log file
//	GATEWAY_ACCESS_LOG_MAX_SIZE_MB     megabytes per file before a roll (100)
//	GATEWAY_ACCESS_LOG_MAX_AGE_DAYS    days to keep rolled files (30)
//	GATEWAY_ACCESS_LOG_MAX_BACKUPS     rolled files to keep by count (0: no limit)
//	GATEWAY_ACCESS_LOG_COMPRESS        gzip rolled files (true)
//	GATEWAY_ACCESS_LOG_SKIP_PATHS      comma-separated paths not to write (none)
func AccessLogConfigFromEnv() AccessLogConfig {
	cfg := AccessLogConfig{
		Path:       os.Getenv("GATEWAY_ACCESS_LOG"),
		MaxSizeMB:  accessLogDefaultMaxSizeMB,
		MaxAgeDays: accessLogDefaultMaxAgeDays,
		Compress:   true,
	}
	if v, err := strconv.Atoi(os.Getenv("GATEWAY_ACCESS_LOG_MAX_SIZE_MB")); err == nil && v > 0 {
		cfg.MaxSizeMB = v
	}
	if v, err := strconv.Atoi(os.Getenv("GATEWAY_ACCESS_LOG_MAX_AGE_DAYS")); err == nil && v > 0 {
		cfg.MaxAgeDays = v
	}
	if v, err := strconv.Atoi(os.Getenv("GATEWAY_ACCESS_LOG_MAX_BACKUPS")); err == nil && v >= 0 {
		cfg.MaxBackups = v
	}
	if v, err := strconv.ParseBool(os.Getenv("GATEWAY_ACCESS_LOG_COMPRESS")); err == nil {
		cfg.Compress = v
	}
	for _, p := range strings.Split(os.Getenv("GATEWAY_ACCESS_LOG_SKIP_PATHS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			cfg.SkipPaths = append(cfg.SkipPaths, p)
		}
	}
	return cfg
}

// AccessLog is the request log file. It is safe for use by many goroutines.
type AccessLog struct {
	mu      sync.Mutex
	file    *lumberjack.Logger
	skip    map[string]struct{}
	stop    chan struct{}
	done    chan struct{}
	lastErr time.Time
}

// NewAccessLog opens the request log file described by cfg. A cfg without a path
// yields a nil log and no error: the gateway then logs to stderr only, as before.
// The file is created here and not on the first request, so a volume that cannot
// be written is reported at start-up.
func NewAccessLog(cfg AccessLogConfig) (*AccessLog, error) {
	if cfg.Path == "" {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(cfg.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	_ = f.Close()

	a := &AccessLog{
		file: &lumberjack.Logger{
			Filename:   cfg.Path,
			MaxSize:    cfg.MaxSizeMB,
			MaxAge:     cfg.MaxAgeDays,
			MaxBackups: cfg.MaxBackups,
			Compress:   cfg.Compress,
		},
		skip: make(map[string]struct{}, len(cfg.SkipPaths)),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	for _, p := range cfg.SkipPaths {
		a.skip[p] = struct{}{}
	}
	go a.rollDaily()
	return a, nil
}

// rollDaily starts a new file at every UTC midnight. Rotation is also when the
// files past the retention age are deleted, so it has to happen even on a day
// with little traffic.
func (a *AccessLog) rollDaily() {
	defer close(a.done)
	for {
		timer := time.NewTimer(time.Until(nextMidnight(time.Now())))
		select {
		case <-a.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		a.mu.Lock()
		err := a.file.Rotate()
		a.mu.Unlock()
		if err != nil {
			a.report(err)
		}
	}
}

// nextMidnight is the start of the next UTC day after now.
func nextMidnight(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

// Write appends one record. A record whose path is skipped is dropped.
func (a *AccessLog) Write(rec AccessRecord) {
	if a == nil {
		return
	}
	if _, skipped := a.skip[rec.Path]; skipped {
		return
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	a.mu.Lock()
	_, err = a.file.Write(append(data, '\n'))
	a.mu.Unlock()
	if err != nil {
		a.report(err)
	}
}

// report tells stderr about a failed write, at most once a minute: a full volume
// fails on every request, and the complaint must not become the flood itself.
func (a *AccessLog) report(err error) {
	a.mu.Lock()
	allow := time.Since(a.lastErr) > time.Minute
	if allow {
		a.lastErr = time.Now()
	}
	a.mu.Unlock()
	if allow {
		gatewayLogger.Error("request log file: write failed", "error", err)
	}
}

// Close stops the daily roll and releases the file. It is for shutdown only:
// the rotation library opens the file again on a later write, so a closed log
// is not a disabled one.
func (a *AccessLog) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	select {
	case <-a.stop:
		a.mu.Unlock()
		return
	default:
	}
	close(a.stop)
	a.mu.Unlock()
	<-a.done
	a.mu.Lock()
	_ = a.file.Close()
	a.mu.Unlock()
}

// AccessRecord is one request as the request log file keeps it.
type AccessRecord struct {
	Timestamp  string `json:"timestamp"`
	Level      string `json:"level"`
	Service    string `json:"service"`
	Method     string `json:"method"`
	Scheme     string `json:"scheme"`
	Host       string `json:"host"`
	Path       string `json:"path"`
	Query      string `json:"query,omitempty"`
	Proto      string `json:"proto"`
	Status     int    `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	// BytesIn is the request's Content-Length, -1 when the request did not give it.
	BytesIn             int    `json:"bytes_in"`
	BytesOut            int    `json:"bytes_out"`
	RemoteAddr          string `json:"remote_addr"`
	ClientIP            string `json:"client_ip"`
	ForwardedFor        string `json:"x_forwarded_for,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Referer             string `json:"referer,omitempty"`
	Origin              string `json:"origin,omitempty"`
	ContentType         string `json:"content_type,omitempty"`
	Accept              string `json:"accept,omitempty"`
	ResponseContentType string `json:"response_content_type,omitempty"`
	RequestID           string `json:"request_id,omitempty"`
	TraceID             string `json:"trace_id,omitempty"`
	TenantID            string `json:"tenant_id,omitempty"`
	UserID              string `json:"user_id,omitempty"`
}

// newAccessRecord describes a request that has been served: sr is the recorder
// the request went through, start the moment it arrived, and the last three
// values are what the request's context and identity holder know.
func newAccessRecord(service string, r *http.Request, sr *statusRecorder, start time.Time, requestID, tenantID, userID string) AccessRecord {
	status := http.StatusOK
	bytesOut := 0
	var responseHeader http.Header = http.Header{}
	if sr != nil {
		status = sr.status
		bytesOut = sr.size
		responseHeader = sr.Header()
	}

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = cut(strings.TrimSpace(strings.Split(p, ",")[0]), accessLogMaxHeader)
	}

	return AccessRecord{
		Timestamp:           start.UTC().Format(time.RFC3339Nano),
		Level:               levelFromStatus(status),
		Service:             service,
		Method:              r.Method,
		Scheme:              scheme,
		Host:                cut(r.Host, accessLogMaxHeader),
		Path:                r.URL.Path,
		Query:               cut(redactQuery(r.URL.RawQuery), accessLogMaxQuery),
		Proto:               r.Proto,
		Status:              status,
		DurationMS:          time.Since(start).Milliseconds(),
		BytesIn:             int(r.ContentLength),
		BytesOut:            bytesOut,
		RemoteAddr:          cut(r.RemoteAddr, accessLogMaxHeader),
		ClientIP:            cut(ClientIP(r), accessLogMaxHeader),
		ForwardedFor:        cut(r.Header.Get("X-Forwarded-For"), accessLogMaxHeader),
		UserAgent:           cut(r.UserAgent(), accessLogMaxHeader),
		Referer:             cut(refererWithoutQuery(r.Referer()), accessLogMaxHeader),
		Origin:              cut(r.Header.Get("Origin"), accessLogMaxHeader),
		ContentType:         mediaType(r.Header.Get("Content-Type")),
		Accept:              cut(r.Header.Get("Accept"), accessLogMaxHeader),
		ResponseContentType: mediaType(responseHeader.Get("Content-Type")),
		RequestID:           requestID,
		TraceID:             traceID(r),
		TenantID:            tenantID,
		UserID:              userID,
	}
}

// cut shortens a free-text value, appending a marker when it did cut.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + accessLogCut
}

// mediaType keeps the type of a Content-Type and drops its parameters.
func mediaType(v string) string {
	if v == "" {
		return ""
	}
	if i := strings.IndexByte(v, ';'); i >= 0 {
		v = v[:i]
	}
	return cut(strings.TrimSpace(v), accessLogMaxHeader)
}

// refererWithoutQuery keeps where a referral came from and drops its query, which
// can carry the same tokens as the request's own query.
func refererWithoutQuery(referer string) string {
	if referer == "" {
		return ""
	}
	u, err := url.Parse(referer)
	if err != nil || u.Host == "" {
		return "[unparseable]"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// traceID is the trace identifier of the request: the W3C traceparent header's,
// else X-Trace-ID.
func traceID(r *http.Request) string {
	if tp := r.Header.Get("traceparent"); tp != "" {
		if parts := strings.Split(strings.TrimSpace(tp), "-"); len(parts) == 4 && len(parts[1]) == 32 {
			return parts[1]
		}
	}
	return cut(r.Header.Get("X-Trace-ID"), accessLogMaxHeader)
}

// secretQueryWords: a query parameter whose name contains one of these (in any
// case) has its value replaced, whatever the parameter is called at the caller.
var secretQueryWords = []string{
	"token", "secret", "password", "passwd", "pwd", "code", "state", "key",
	"session", "assert", "credential", "authorization", "saml", "jwt", "sig",
}

// redactQuery writes the query back with its parameters in name order and the
// values of the secret-looking ones replaced.
func redactQuery(raw string) string {
	if raw == "" {
		return ""
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return "[unparseable]"
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	first := true
	for _, name := range names {
		write := func(value string) {
			if !first {
				b.WriteByte('&')
			}
			first = false
			b.WriteString(url.QueryEscape(name))
			b.WriteByte('=')
			b.WriteString(value)
		}
		if isSecretQueryName(name) {
			write("[redacted]")
			continue
		}
		for _, value := range values[name] {
			write(url.QueryEscape(value))
		}
	}
	return b.String()
}

// isSecretQueryName says whether a parameter's value is replaced.
func isSecretQueryName(name string) bool {
	name = strings.ToLower(name)
	for _, word := range secretQueryWords {
		if strings.Contains(name, word) {
			return true
		}
	}
	return false
}
