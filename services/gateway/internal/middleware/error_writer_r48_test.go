package middleware

// (#640 R48) WriteError must echo the MOUNTED chain's request id (RequestIDKey),
// not mint a fresh UUID - the X-Request-ID header and the body request_id must
// match for error correlation.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteError_UsesChainRequestID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), RequestIDKey, "chain-id-640"))
	w := httptest.NewRecorder()
	WriteError(w, req, http.StatusTooManyRequests, "rate_limited", "slow down")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "chain-id-640") {
		t.Fatalf("body request_id must be the chain id, got: %s", w.Body.String())
	}
}
