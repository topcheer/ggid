package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#680 R62) invalid-key 401 emits a dedicated security event (JWT-side canon parity).
func TestWriteAPIKeyError_SecurityEvent(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-API-Key", "guess-attempt")
	writeAPIKeyError(httptest.NewRecorder(), req, "invalid API key")
	if !strings.Contains(buf.String(), "api key auth rejected") || !strings.Contains(buf.String(), "invalid API key") {
		t.Fatalf("security event missing: %q", buf.String())
	}
}
