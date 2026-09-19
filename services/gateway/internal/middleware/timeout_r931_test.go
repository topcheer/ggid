package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// (#931 R49) the 504 path must mark the connection for close (and attempt a
// bounded write deadline): a client that stops reading used to pin the
// outer handler forever on the 504 Write with no server-level deadline to
// reclaim it.
func TestTimeoutMiddleware_504ConnectionClose_R931(t *testing.T) {
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	h := TimeoutMiddleware(&TimeoutConfig{Default: 30 * time.Millisecond})(slow)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/whatever", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status: got %d want 504 (#931)", rr.Code)
	}
	if got := rr.Header().Get("Connection"); got != "close" {
		t.Fatalf("Connection header on 504: got %q want \"close\" (#931)", got)
	}
}
