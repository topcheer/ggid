package server

import (
	"encoding/json"

	"github.com/ggid/ggid/services/auth/internal/service"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#53 batch-4 R241 sa-114) fabricated reads retired as honest-partial:
// real fields stay, invented fields are null (distinguishable from
// enforced values), and the brute-force PUT is an honest 501.
func TestLoginSecurity_HonestPartial(t *testing.T) {
	h := &Handler{authSvc: &service.AuthService{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-security", nil)
	w := httptest.NewRecorder()
	h.handleLoginSecurity(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"session_timeout", "ip_allowlist", "geo_restrictions"} {
		if v, ok := resp[k]; !ok || v != nil {
			t.Errorf("%s must be explicitly null, got %v", k, resp[k])
		}
	}
	if resp["mfa_required"] == nil {
		t.Error("mfa_required must be present (real read)")
	}
}

func TestRateLimits_HonestPartial(t *testing.T) {
	h := &Handler{authSvc: &service.AuthService{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/rate-limits", nil)
	w := httptest.NewRecorder()
	h.handleRateLimits(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["login_rate_limit"] == nil {
		t.Error("login_rate_limit must be present (real)")
	}
	for _, k := range []string{"register_rate_limit", "ip_rate_limit", "tenant_rate_limit", "register_window_seconds", "ip_window_seconds", "tenant_window_seconds"} {
		if v, ok := resp[k]; !ok || v != nil {
			t.Errorf("%s must be explicitly null, got %v", k, resp[k])
		}
	}
}

func TestBruteForceConfig_PutIsHonest501(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/brute-force/config",
		nil)
	w := httptest.NewRecorder()
	h.handleBruteForceConfig(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("got %d want 501 (no fabricated 'updated')", w.Code)
	}
}
