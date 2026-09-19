package server

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func b64seg(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// (#900 R35) POST body transport (the spec-declared shape) works and keeps
// credentials out of gateway/nginx access logs.
func TestTokenClaims_PostBody_R900(t *testing.T) {
	tok := b64seg(`{"alg":"RS256","typ":"JWT"}`) + "." + b64seg(`{"sub":"u1"}`) + ".sig"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/token/claims",
		strings.NewReader(`{"token":"`+tok+`"}`))
	w := httptest.NewRecorder()
	handleTokenClaims(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for POST body transport, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"sub":"u1"`) {
		t.Errorf("expected decoded claims in response, got: %s", w.Body.String())
	}
}

func TestTokenClaims_OversizedToken_R900(t *testing.T) {
	huge := strings.Repeat("a", 17<<10) + ".x"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token/claims?token="+huge, nil)
	w := httptest.NewRecorder()
	handleTokenClaims(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized token, got %d", w.Code)
	}
}

// Garbage payload JSON must be an honest 400, not a null-claims 200.
func TestTokenClaims_GarbagePayloadJSON_R900(t *testing.T) {
	tok := b64seg(`{"alg":"RS256"}`) + "." + b64seg("not-json{")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token/claims?token="+tok, nil)
	w := httptest.NewRecorder()
	handleTokenClaims(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for garbage payload JSON, got %d: %s", w.Code, w.Body.String())
	}
}

func TestTokenClaims_MalformedPostBody_R900(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/token/claims",
		strings.NewReader(`{"token":`))
	w := httptest.NewRecorder()
	handleTokenClaims(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed POST body, got %d", w.Code)
	}
}

// (#901 R36) a POST body over the 1MB MaxBytesReader cap is a size
// rejection: must be 413 (same policy as the 16KB token cap below), not a
// misclassified 400 "invalid JSON body".
func TestTokenClaims_PostBodyTooLarge_R36(t *testing.T) {
	huge := `{"token":"` + strings.Repeat("a", 2<<20) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/token/claims", strings.NewReader(huge))
	w := httptest.NewRecorder()
	handleTokenClaims(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >1MB POST body, got %d: %s (#901 R36)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "request body too large") {
		t.Fatalf("expected honest 'request body too large', got %s (#901 R36)", w.Body.String())
	}
}
