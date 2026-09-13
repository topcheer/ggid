package httpserver

// (#606 R36) the third #603 twin: /api/v1/policies/rate-limits persisted
// arbitrary keys/values with no gates. Pins gates + key allowlist.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPolicyRateLimits_GatedAndCapped(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	body := `{"default_rpm": 1000000000, "evil_key": 1}`

	// no admin scope -> 403
	w := httptest.NewRecorder()
	s.handleRateLimits(w, httptest.NewRequest(http.MethodPut, "/api/v1/policies/rate-limits", bytes.NewReader([]byte(body))))
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated PUT must 403, got %d", w.Code)
	}
	// scope but no tenant -> 403
	req := httptest.NewRequest(http.MethodPut, "/api/v1/policies/rate-limits", bytes.NewReader([]byte(body)))
	req.Header.Set("X-Scopes", "tenant:admin")
	w = httptest.NewRecorder()
	s.handleRateLimits(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing tenant must 403, got %d", w.Code)
	}
	// both gates, unknown key -> 400
	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/policies/rate-limits", bytes.NewReader([]byte(body)))
	req2.Header.Set("X-Scopes", "tenant:admin")
	req2.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440004")
	w = httptest.NewRecorder()
	s.handleRateLimits(w, req2)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown key must 400, got %d: %s", w.Code, w.Body.String())
	}
	// known key clamped
	req3 := httptest.NewRequest(http.MethodPut, "/api/v1/policies/rate-limits", bytes.NewReader([]byte(`{"default_rpm": 1000000000}`)))
	req3.Header.Set("X-Scopes", "tenant:admin")
	req3.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440004")
	w = httptest.NewRecorder()
	s.handleRateLimits(w, req3)
	if w.Code != http.StatusOK {
		t.Fatalf("clamped PUT must succeed, got %d", w.Code)
	}
	globalRateLimits.mu.RLock()
	v, _ := globalRateLimits.config["default_rpm"].(float64)
	globalRateLimits.mu.RUnlock()
	if v != 100000 {
		t.Fatalf("rpm must clamp to 100000, got %v", v)
	}
}
