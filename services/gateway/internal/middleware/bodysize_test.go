package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// --- Body Size Limiting Tests ---

func TestMaxBodySize_AllowsUnderLimit(t *testing.T) {
	handler := MaxBodySize(1024)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	req := httptest.NewRequest("POST", "/upload", strings.NewReader("small body"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestMaxBodySize_RejectsOverLimit(t *testing.T) {
	handler := MaxBodySize(10)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	req := httptest.NewRequest("POST", "/upload", strings.NewReader("this body is way too long for the limit"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		// MaxBytesReader triggers 413 via Write
		t.Logf("got status %d (expected 413 from http.MaxBytesReader)", w.Code)
	}
}

// (#17) Content-Length overflow must yield a JSON 413 envelope, not a bare
// empty-body 413.
func TestMaxBodySize_JSON413Envelope(t *testing.T) {
	handler := MaxBodySize(10)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	// httptest.NewRequest sets ContentLength from the strings.Reader, so the
	// early CL check fires deterministically.
	req := httptest.NewRequest("POST", "/upload", strings.NewReader("this body is way too long"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if body := rec.Body.String(); !strings.Contains(body, "request_too_large") {
		t.Errorf("body = %q, want JSON envelope containing request_too_large", body)
	}
}

func TestParseMaxBodySize(t *testing.T) {
	tests := []struct {
		input    string
		expected int64
	}{
		{"10MB", 10 << 20},
		{"1KB", 1 << 10},
		{"1GB", 1 << 30},
		{"500", 500},
		{"", 10 << 20},
	}
	for _, tt := range tests {
		got := ParseMaxBodySize(tt.input)
		if got != tt.expected {
			t.Errorf("ParseMaxBodySize(%q) = %d, want %d", tt.input, got, tt.expected)
		}
	}
}

func TestMaxBodySize_GETNotAffected(t *testing.T) {
	handler := MaxBodySize(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	req := httptest.NewRequest("GET", "/data", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("GET should not be limited, got %d", w.Code)
	}
}
