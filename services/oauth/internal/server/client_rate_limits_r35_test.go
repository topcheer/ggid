package server

// (#603 R35) floor-only family fixed: huge values used to persist a
// disable-limiter switch per client; now clamped.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientRateLimits_CapsClamped(t *testing.T) {
	body := `{"requests_per_min": 1000000000, "burst": 99999999, "daily_quota": 999999999999}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/clients/11111111-1111-1111-1111-111111111111/rate-limits", bytes.NewReader([]byte(body)))
	req.Header.Set("X-Scopes", "platform:admin") // (#639 R48) PUT is admin-gated
	w := httptest.NewRecorder()
	handleClientRateLimits(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("clamped PUT should still succeed, got %d: %s", w.Code, w.Body.String())
	}
	clientRateLimitStore.RLock()
	cfg := clientRateLimitStore.configs["11111111-1111-1111-1111-111111111111"]
	clientRateLimitStore.RUnlock()
	if cfg == nil {
		t.Fatal("config not stored")
	}
	if cfg.RequestsPerMin != 100000 || cfg.Burst != 10000 || cfg.DailyQuota != 10000000 {
		t.Fatalf("caps not clamped: %+v", cfg)
	}
}

// (#645 R50) POST is a mutation arm and must hit the same admin gate; the
// live route reaches the handler through the /clients/ dispatcher.
func TestClientRateLimits_POSTGatedAndRouteLive(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/11111111-1111-1111-1111-111111111112/rate-limits",
		bytes.NewReader([]byte(`{"requests_per_min":10,"burst":5,"daily_quota":100}`)))
	w := httptest.NewRecorder()
	handleClientRateLimits(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated POST must 403, got %d: %s", w.Code, w.Body.String())
	}
	req.Header.Set("X-Scopes", "platform:admin")
	w = httptest.NewRecorder()
	handleClientRateLimits(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gated POST must 200, got %d: %s", w.Code, w.Body.String())
	}
}
