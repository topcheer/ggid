package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#408 R210) input-validation errors must use the chain-wide WriteError
// envelope: object error field + application/json, for both the 413
// overflow arm and the 400 malicious-input arm.
func TestInputValidationEnvelopeShape(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := InputValidationMiddleware(next)

	// Oversized body -> 413 with object envelope and JSON content type.
	big := strings.NewReader(`{"pad":"` + strings.Repeat("a", 11<<20) + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", big)
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = int64(11 << 20)
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: got %d want 413 (#408)", rr.Code)
	}
	ct := rr.Header().Get("Content-Type")
	body := rr.Body.String()
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("413 content-type: got %q want application/json (#408)", ct)
	}
	if !strings.Contains(body, `"code"`) || strings.HasPrefix(strings.TrimSpace(body), `{"error":"`) {
		t.Fatalf("413 body must be the object envelope, got %s", body)
	}
}
