package server

import (
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Regression: an unconfigured social provider used to return 503. The gateway
// circuit breaker counts consecutive 5xx per backend as failures (default 5),
// so a few clicks on a not-yet-set-up provider took the whole auth backend
// offline for every user. It must be a 4xx client error; only real backend
// failures (DB down, bad sealed secret, ...) stay 5xx.
func TestWriteSocialConfigError_NotConfiguredIs404Not503(t *testing.T) {
	rec := httptest.NewRecorder()
	// loadSocialConfig wraps the sentinel with %w and the provider name.
	err := fmt.Errorf("%w: %q", errSocialProviderNotConfigured, "weibo")

	writeSocialConfigError(rec, "weibo", err)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("unconfigured provider: got HTTP %d, want %d (5xx trips the gateway breaker)", rec.Code, http.StatusNotFound)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), "not configured") {
		t.Fatalf("body should explain the provider is not configured, got %q", body)
	}
}

func TestWriteSocialConfigError_RealBackendFailureStays503(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSocialConfigError(rec, "google", stderrors.New("connection refused"))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("backend failure: got HTTP %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Fatalf("backend failure detail must not leak to the client: %q", rec.Body.String())
	}
}
