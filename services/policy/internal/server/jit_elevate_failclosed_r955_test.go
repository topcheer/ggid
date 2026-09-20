package httpserver

// (#955 R57) jit-elevate header strings used uuid.MustParse: any non-UUID
// X-Tenant-ID or X-User-ID panicked the handler into a stable 500 (PanicRecovery
// kept the process alive but the surface was spammable on direct connect).
// Pinned: honest 400s, fail-closed per #948 canon.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestJITElevateHeaderParseFailClosed_r955(t *testing.T) {
	s := &HTTPServer{}
	const validT = "11111111-1111-1111-1111-111111111111"
	const validU = "22222222-2222-2222-2222-222222222222"

	cases := []struct {
		name   string
		tenant string
		user   string
		want   int
	}{
		{"garbage X-Tenant-ID -> 400 (was panic/500)", "not-a-uuid", validU, http.StatusBadRequest},
		{"garbage X-User-ID -> 400 (was panic/500)", validT, "me", http.StatusBadRequest},
		{"empty X-User-ID -> 403 auth required", validT, "", http.StatusForbidden},
		{"valid headers, nil body -> 400 invalid JSON (no panic)", validT, validU, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/jit-elevate", nil)
			req.Header.Set("X-Tenant-ID", c.tenant)
			if c.user != "" {
				req.Header.Set("X-User-ID", c.user)
			}
			w := httptest.NewRecorder()
			s.handleJITElevate(w, req) // pre-fix: panics on the first two cases
			if w.Code != c.want {
				t.Fatalf("got %d, want %d (body: %s)", w.Code, c.want, w.Body.String())
			}
		})
	}
}
