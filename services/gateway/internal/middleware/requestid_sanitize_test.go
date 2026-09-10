package middleware

// (#469 leg c R263) client-supplied X-Request-ID is kept only when it is a
// short printable-ASCII token; control chars / oversized values get a fresh
// UUID so logs and audit trails cannot be polluted via the header.
import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestID_SanitizeRejects(t *testing.T) {
	bad := []string{
		"injected\nsecond-line",  // log forging
		"tab\tid",                // control char
		strings.Repeat("a", 129), // oversized
		"leading ",               // space
		"\x00",                   // NUL
	}
	for _, v := range bad {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", v)
		RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rr, req)
		got := rr.Header().Get("X-Request-ID")
		if got == v {
			t.Errorf("value %q must not pass through", v)
		}
		if got == "" || len(got) > 128 || strings.ContainsAny(got, "\n\t\x00 ") {
			t.Errorf("sanitized value invalid: %q", got)
		}
	}
}

func TestRequestID_SanitizeAccepts(t *testing.T) {
	for _, v := range []string{"req-abc-123", "0af7651916cd43dd844849435e51ee63", "trace-xyz:span-1"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", v)
		RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rr, req)
		if got := rr.Header().Get("X-Request-ID"); got != v {
			t.Errorf("legit correlation id %q must pass, got %q", v, got)
		}
	}
}
