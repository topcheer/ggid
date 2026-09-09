package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#53 batch-4 R238) introspection-config: fabricated read retired - GET
// falls back to defaults when unconfigured (nil pool here), PUT is admin
// gated, range validated, and honest about the store being unavailable.
func TestIntrospectionConfig_GetDefaults_NoPool(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/introspection/config", nil)
	w := httptest.NewRecorder()
	h.handleIntrospectionConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"cache_ttl":60`) {
		t.Fatalf("defaults missing: %s", w.Body.String())
	}
}

func TestIntrospectionConfig_PutGates(t *testing.T) {
	h := &Handler{}
	// non-admin: 403 before anything else
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/introspection/config",
		strings.NewReader(`{"enabled":false}`))
	w := httptest.NewRecorder()
	h.handleIntrospectionConfig(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w.Code)
	}
	// admin + bad ttl: 400 validation
	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/auth/introspection/config",
		strings.NewReader(`{"cache_ttl":99999}`))
	req2.Header.Set("X-Scopes", "platform:admin")
	w2 := httptest.NewRecorder()
	h.handleIntrospectionConfig(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("bad ttl: got %d want 400", w2.Code)
	}
	// admin + valid body + nil pool: 503 honest (not fabricated 200)
	req3 := httptest.NewRequest(http.MethodPut, "/api/v1/auth/introspection/config",
		strings.NewReader(`{"cache_ttl":120}`))
	req3.Header.Set("X-Scopes", "platform:admin")
	w3 := httptest.NewRecorder()
	h.handleIntrospectionConfig(w3, req3)
	if w3.Code != http.StatusServiceUnavailable {
		t.Fatalf("admin nil-pool: got %d want 503", w3.Code)
	}
}
