package middleware

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if sc.Text() != "" {
			lines = append(lines, sc.Text())
		}
	}
	return lines
}

func newTestAccessLog(t *testing.T, cfg AccessLogConfig) (*AccessLog, string) {
	t.Helper()
	if cfg.Path == "" {
		cfg.Path = filepath.Join(t.TempDir(), "access.log")
	}
	if cfg.MaxSizeMB == 0 {
		cfg.MaxSizeMB = 100
	}
	if cfg.MaxAgeDays == 0 {
		cfg.MaxAgeDays = 30
	}
	a, err := NewAccessLog(cfg)
	if err != nil {
		t.Fatalf("NewAccessLog: %v", err)
	}
	t.Cleanup(a.Close)
	return a, cfg.Path
}

func TestRedactQueryReplacesSecretLookingValues(t *testing.T) {
	got := redactQuery("client_id=gcid_1&code=GqXy&state=abc123&access_token=eyJhbGci&redirect_uri=https%3A%2F%2Fa.example%2Fcb&grant_type=authorization_code&Password=hunter2&code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")
	want := "Password=[redacted]&access_token=[redacted]&client_id=gcid_1&code=[redacted]&code_challenge=[redacted]&grant_type=authorization_code&redirect_uri=https%3A%2F%2Fa.example%2Fcb&state=[redacted]"
	if got != want {
		t.Fatalf("redactQuery:\n got %s\nwant %s", got, want)
	}
	for _, secret := range []string{"GqXy", "abc123", "eyJhbGci", "hunter2", "E9Melhoa"} {
		if strings.Contains(got, secret) {
			t.Errorf("the value %q of a secret-looking parameter survived", secret)
		}
	}
	if redactQuery("") != "" {
		t.Errorf("an empty query stays empty")
	}
	if got := redactQuery("a=%zz"); got != "[unparseable]" {
		t.Errorf("a query that cannot be parsed is named so, got %q", got)
	}
}

func TestAccessLogConfigFromEnv(t *testing.T) {
	t.Setenv("GATEWAY_ACCESS_LOG", "")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_SIZE_MB", "")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_AGE_DAYS", "")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_BACKUPS", "")
	t.Setenv("GATEWAY_ACCESS_LOG_COMPRESS", "")
	t.Setenv("GATEWAY_ACCESS_LOG_SKIP_PATHS", "")
	cfg := AccessLogConfigFromEnv()
	if cfg.Path != "" || cfg.MaxSizeMB != 100 || cfg.MaxAgeDays != 30 || cfg.MaxBackups != 0 || !cfg.Compress || len(cfg.SkipPaths) != 0 {
		t.Fatalf("defaults: %+v", cfg)
	}

	t.Setenv("GATEWAY_ACCESS_LOG", "/var/log/ggid/gateway-access.log")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_SIZE_MB", "50")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_AGE_DAYS", "7")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_BACKUPS", "10")
	t.Setenv("GATEWAY_ACCESS_LOG_COMPRESS", "false")
	t.Setenv("GATEWAY_ACCESS_LOG_SKIP_PATHS", " /healthz, /readyz ,,")
	cfg = AccessLogConfigFromEnv()
	if cfg.Path != "/var/log/ggid/gateway-access.log" || cfg.MaxSizeMB != 50 || cfg.MaxAgeDays != 7 || cfg.MaxBackups != 10 || cfg.Compress {
		t.Fatalf("settings from the environment: %+v", cfg)
	}
	if len(cfg.SkipPaths) != 2 || cfg.SkipPaths[0] != "/healthz" || cfg.SkipPaths[1] != "/readyz" {
		t.Fatalf("skip paths: %+v", cfg.SkipPaths)
	}

	// A value that is not a number, or zero, leaves the default in place.
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_SIZE_MB", "big")
	t.Setenv("GATEWAY_ACCESS_LOG_MAX_AGE_DAYS", "0")
	if cfg = AccessLogConfigFromEnv(); cfg.MaxSizeMB != 100 || cfg.MaxAgeDays != 30 {
		t.Fatalf("a bad value did not fall back to the default: %+v", cfg)
	}
}

func TestNewAccessLogWithoutPathIsNil(t *testing.T) {
	a, err := NewAccessLog(AccessLogConfig{})
	if err != nil || a != nil {
		t.Fatalf("no path: got %v, %v; want nil, nil", a, err)
	}
	a.Write(AccessRecord{Path: "/x"}) // a nil log is a no-op
	a.Close()
}

func TestAccessLogWritesOneJSONLinePerRequest(t *testing.T) {
	a, path := newTestAccessLog(t, AccessLogConfig{})
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the file is created when the log is opened: %v", err)
	}
	a.Write(AccessRecord{Timestamp: "2026-12-18T10:00:00Z", Level: "info", Service: "s", Method: "GET", Path: "/a", Status: 200})
	a.Write(AccessRecord{Timestamp: "2026-12-18T10:00:01Z", Level: "warn", Service: "s", Method: "POST", Path: "/b?x=1", Query: "x=[redacted]", Status: 401, BytesIn: -1})

	lines := readLines(t, path)
	if len(lines) != 2 {
		t.Fatalf("lines: %d; want 2", len(lines))
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 1 is not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line 2 is not JSON: %v", err)
	}
	if first["path"] != "/a" || first["status"] != float64(200) || first["level"] != "info" {
		t.Errorf("first record: %v", first)
	}
	if _, has := first["query"]; has {
		t.Errorf("an empty query is left out, got %v", first)
	}
	if second["query"] != "x=[redacted]" || second["bytes_in"] != float64(-1) || second["bytes_out"] != float64(0) {
		t.Errorf("second record: %v", second)
	}
}

func TestAccessLogSkipsConfiguredPaths(t *testing.T) {
	a, path := newTestAccessLog(t, AccessLogConfig{SkipPaths: []string{"/healthz", "/readyz"}})
	a.Write(AccessRecord{Path: "/healthz"})
	a.Write(AccessRecord{Path: "/readyz"})
	a.Write(AccessRecord{Path: "/readyz/deep"})
	if lines := readLines(t, path); len(lines) != 1 {
		t.Fatalf("only the path that is not skipped is written; lines: %d (%v)", len(lines), lines)
	}
}

func TestAccessLogConcurrentWrites(t *testing.T) {
	a, path := newTestAccessLog(t, AccessLogConfig{})
	const goroutines, perGoroutine = 20, 25
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				a.Write(AccessRecord{Path: "/g" + strconv.Itoa(g), Status: 200, BytesOut: i})
			}
		}(g)
	}
	wg.Wait()
	if n := len(readLines(t, path)); n != goroutines*perGoroutine {
		t.Fatalf("lines: %d; want %d", n, goroutines*perGoroutine)
	}
}

func TestAccessLogCloseTwice(t *testing.T) {
	a, _ := newTestAccessLog(t, AccessLogConfig{})
	a.Close()
	a.Close() // the cleanup registered by the helper closes it a second time
}

func TestNewAccessRecordDescribesTheRequest(t *testing.T) {
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := httptest.NewRequest(http.MethodPost, "http://auth.example/oauth/token?client_id=gcid_1&code=SECRET", strings.NewReader("grant_type=authorization_code"))
	r.RemoteAddr = "203.0.113.7:5555"
	r.Host = "auth.ggid.dev"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-Forwarded-For", "198.51.100.9, 10.42.0.9")
	r.Header.Set("User-Agent", strings.Repeat("u", 700))
	r.Header.Set("Referer", "https://console.example/login?code=SECRET#frag")
	r.Header.Set("Origin", "https://console.example")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	r.Header.Set("Authorization", "Bearer SECRET")

	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	sr := &statusRecorder{ResponseWriter: w, status: 201}
	sr.size = 42

	rec := newAccessRecord("ggid-gateway", r, sr, start, "req-1", "tenant-1", "user-1")

	checks := map[string]struct{ got, want string }{
		"timestamp":   {rec.Timestamp, "2026-12-18T10:00:00Z"},
		"level":       {rec.Level, "info"},
		"service":     {rec.Service, "ggid-gateway"},
		"method":      {rec.Method, "POST"},
		"scheme":      {rec.Scheme, "https"},
		"host":        {rec.Host, "auth.ggid.dev"},
		"path":        {rec.Path, "/oauth/token"},
		"query":       {rec.Query, "client_id=gcid_1&code=[redacted]"},
		"proto":       {rec.Proto, "HTTP/1.1"},
		"remote_addr": {rec.RemoteAddr, "203.0.113.7:5555"},
		"client_ip":   {rec.ClientIP, "203.0.113.7"},
		"forwarded":   {rec.ForwardedFor, "198.51.100.9, 10.42.0.9"},
		"referer":     {rec.Referer, "https://console.example/login"},
		"origin":      {rec.Origin, "https://console.example"},
		"req type":    {rec.ContentType, "application/x-www-form-urlencoded"},
		"resp type":   {rec.ResponseContentType, "application/json"},
		"accept":      {rec.Accept, "application/json"},
		"request_id":  {rec.RequestID, "req-1"},
		"trace_id":    {rec.TraceID, "4bf92f3577b34da6a3ce929d0e0e4736"},
		"tenant_id":   {rec.TenantID, "tenant-1"},
		"user_id":     {rec.UserID, "user-1"},
	}
	for name, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: got %q, want %q", name, c.got, c.want)
		}
	}
	if rec.Status != 201 || rec.BytesOut != 42 || rec.BytesIn != 29 {
		t.Errorf("status %d, bytes out %d, bytes in %d; want 201, 42, 29 (the body is 29 bytes)", rec.Status, rec.BytesOut, rec.BytesIn)
	}
	if len(rec.UserAgent) != accessLogMaxHeader+len(accessLogCut) || !strings.HasSuffix(rec.UserAgent, accessLogCut) {
		t.Errorf("a long User-Agent is cut to %d characters, got %d", accessLogMaxHeader+len(accessLogCut), len(rec.UserAgent))
	}
	data, _ := json.Marshal(rec)
	if strings.Contains(string(data), "SECRET") || strings.Contains(string(data), "Bearer") || strings.Contains(string(data), "grant_type") {
		t.Errorf("the record carries a credential, the request body or a secret value: %s", data)
	}
}

func TestNewAccessRecordWithoutARecorder(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://example/x", nil)
	rec := newAccessRecord("s", r, nil, time.Now(), "", "", "")
	if rec.Status != 200 || rec.Scheme != "http" || rec.Referer != "" || rec.TraceID != "" {
		t.Fatalf("without a recorder the defaults hold: %+v", rec)
	}
}

func TestRequestLoggerWritesToTheAccessLog(t *testing.T) {
	a, path := newTestAccessLog(t, AccessLogConfig{})
	sl := NewStructuredLogger("ggid-gateway")
	sl.logger = log.New(io.Discard, "", 0)
	sl.AttachAccessLog(a)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("hello"))
	})
	handler := RequestLogger(sl)(next)

	r := httptest.NewRequest(http.MethodGet, "http://example/api/v1/users?limit=5&token=T0PSECRET", nil)
	r.RemoteAddr = "198.51.100.4:1234"
	r = r.WithContext(context.WithValue(r.Context(), RequestIDKey, "req-42"))
	handler.ServeHTTP(httptest.NewRecorder(), r)

	lines := readLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("lines: %d; want 1", len(lines))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if rec["path"] != "/api/v1/users" || rec["status"] != float64(201) || rec["bytes_out"] != float64(5) ||
		rec["request_id"] != "req-42" || rec["client_ip"] != "198.51.100.4" || rec["service"] != "ggid-gateway" {
		t.Fatalf("the record does not describe the request: %v", rec)
	}
	if rec["query"] != "limit=5&token=[redacted]" {
		t.Fatalf("query: %v", rec["query"])
	}
	if _, err := time.Parse(time.RFC3339Nano, rec["timestamp"].(string)); err != nil {
		t.Fatalf("timestamp: %v", err)
	}
}

// readFirstLineAny reads the first line of a rolled file, compressed or not.
func readFirstLineAny(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatalf("gzip %s: %v", path, err)
		}
		defer zr.Close()
		r = zr
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && line == "" {
		t.Fatalf("read %s: %v", path, err)
	}
	return line
}

func TestNextMidnight(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 59, 59, 0, time.FixedZone("CST", 8*3600))
	got := nextMidnight(now)
	if want := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("nextMidnight: got %v, want %v", got, want)
	}
	if got := nextMidnight(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("at midnight the next one is a day later: %v", got)
	}
}

func TestAccessLogRotatesAndKeepsTheSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	a, err := NewAccessLog(AccessLogConfig{Path: path, MaxSizeMB: 5, MaxAgeDays: 30, MaxBackups: 0, Compress: true})
	if err != nil {
		t.Fatalf("NewAccessLog: %v", err)
	}
	defer a.Close()
	if a.file.Filename != path || a.file.MaxSize != 5 || a.file.MaxAge != 30 || a.file.MaxBackups != 0 || !a.file.Compress {
		t.Fatalf("the rotation settings did not reach the file: %+v", a.file)
	}
	a.Write(AccessRecord{Path: "/first"})
	if err := a.file.Rotate(); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	a.Write(AccessRecord{Path: "/second"})

	// The first line went into the rolled file, the second into the new one.
	if lines := readLines(t, path); len(lines) != 1 || !strings.Contains(lines[0], "/second") {
		t.Fatalf("after a roll the new file holds the new request: %v", lines)
	}
	// A rolled file is named access-<time>.log. The rotation library compresses it in a
	// background goroutine started by Rotate, so the plain file and the .gz being written
	// exist together for a moment: wait until only the compressed one is left.
	var rolled []string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		rolled, _ = filepath.Glob(filepath.Join(dir, "access-*.log*"))
		if len(rolled) == 1 && strings.HasSuffix(rolled[0], ".gz") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rolled files after the background compression: %v", rolled)
		}
	}
	if lines := readFirstLineAny(t, rolled[0]); !strings.Contains(lines, "/first") {
		t.Fatalf("the rolled file holds the earlier request: %q", lines)
	}
}
