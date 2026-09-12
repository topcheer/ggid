package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostValidation_AllowExact_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts: []string{"api.example.com", "console.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Allowed host
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "api.example.com"
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Errorf("expected 200 for allowed host, got %d", rr.Code)
	}
}

func TestHostValidation_Disallowed_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts: []string{"api.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Disallowed host → 403
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "evil.attacker.com"
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestHostValidation_EmptyAllowlist_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// No allowlist = allow all
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "anything.com"
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Errorf("expected 200 with no allowlist, got %d", rr.Code)
	}
}

func TestHostValidation_PortStripping_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts:       []string{"api.example.com"},
		AllowPortStripping: true,
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Host with port that matches after stripping
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "api.example.com:8080"
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Errorf("expected 200 with port stripping, got %d", rr.Code)
	}
}

func TestHostValidation_PortNotAllowed_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts:       []string{"api.example.com"},
		AllowPortStripping: true,
		AllowedPorts:       []string{"443"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Port 8080 not in allowed ports
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "api.example.com:8080"
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 for disallowed port, got %d", rr.Code)
	}
}

func TestHostValidation_PortAllowed_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts:       []string{"api.example.com"},
		AllowPortStripping: true,
		AllowedPorts:       []string{"443", "8080"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Port 8080 in allowed ports
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "api.example.com:8080"
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Errorf("expected 200 for allowed port, got %d", rr.Code)
	}
}

func TestHostValidation_CaseInsensitive_C22(t *testing.T) {
	h := HostValidation(HostValidationConfig{
		AllowedHosts: []string{"API.Example.COM"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// Lowercase host should match uppercase config
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "api.example.com"
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Errorf("expected 200 case-insensitive match, got %d", rr.Code)
	}
}

// (#562 R321) reject arms emit slog traces - the reject used to be silent
// (zero slog in the file). Capture via slog default handler swap.
func TestHostValidation_RejectsLog_R321(t *testing.T) {
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(orig)

	h := HostValidation(HostValidationConfig{AllowedHosts: []string{"ok.example.com"}})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("disallowed host reached downstream (#562 R321)")
	}))
	req := httptest.NewRequest(http.MethodGet, "http://evil.example.com/x", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	if !strings.Contains(buf.String(), "Host not allowed") {
		t.Fatalf("reject emitted no trace: %q (#562 R321)", buf.String())
	}
}
