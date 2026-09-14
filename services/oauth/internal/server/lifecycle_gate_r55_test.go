package server

// (#662/#664 R55) lifecycle config PUT gated; usage-policy bounds enforced.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLifecycleConfig_PutGated(t *testing.T) {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/client-lifecycle/config",
		strings.NewReader(`{"refresh_token_rotation":"reuse"}`))
	w := httptest.NewRecorder()
	handleClientLifecycleConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated lifecycle PUT must 403, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUsagePolicy_Bounds(t *testing.T) {
	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/clients/c1/usage-policy",
			strings.NewReader(body))
		req.Header.Set("X-Scopes", "platform:admin") // gate precedes bounds
		w := httptest.NewRecorder()
		handleUsagePolicy(w, req)
		return w.Code
	}
	if c := put(`{"max_tokens_per_day":1000,"max_requests_per_min":0,"rate_limit_strategy":"token_bucket","allowed_scopes":["openid"]}`); c != http.StatusBadRequest {
		t.Fatalf("zero requests/min must 400, got %d", c)
	}
	if c := put(`{"max_tokens_per_day":1000,"max_requests_per_min":50,"rate_limit_strategy":"ad-hoc","allowed_scopes":["openid"]}`); c != http.StatusBadRequest {
		t.Fatalf("free-form strategy must 400, got %d", c)
	}
	if c := put(`{"max_tokens_per_day":1000,"max_requests_per_min":50,"rate_limit_strategy":"token_bucket","allowed_scopes":["openid"]}`); c != http.StatusOK {
		t.Fatalf("valid policy must 200, got %d", c)
	}
}
