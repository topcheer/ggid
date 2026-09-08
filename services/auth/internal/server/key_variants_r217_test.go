package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#420 R217) query-keyed breach-warnings read and path-keyed session
// re-evaluation get key validation + admin gates.
func TestKeyVariants_GatesAndValidation(t *testing.T) {
	h := &Handler{}

	// breach-warnings: invalid uuid -> 400; valid without admin -> 403.
	for _, tc := range []struct {
		uid    string
		scopes string
		want   int
	}{{"attacker-chosen-arbitrary-string", "", http.StatusBadRequest},
		{uuid.New().String(), "", http.StatusForbidden}} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/auth/breach-warnings?user_id="+tc.uid, nil)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		h.handleBreachWarnings(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("breach-warnings uid=%q: got %d want %d (#420)", tc.uid, rr.Code, tc.want)
		}
	}

	// session-reevaluate: oversized session_id -> 400; non-admin -> 403.
	long := strings.Repeat("s", 129)
	for _, tc := range []struct {
		sid    string
		scopes string
		want   int
	}{{long, "", http.StatusBadRequest},
		{"sess-1", "", http.StatusForbidden}} {
		req := httptest.NewRequest(http.MethodPost,
			"/api/v1/auth/sessions/"+tc.sid+"/reevaluate",
			strings.NewReader(`{"ip_address":"203.0.113.9"}`))
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		h.handleSessionReevaluate(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("reevaluate sid-len=%d: got %d want %d (#420)", len(tc.sid), rr.Code, tc.want)
		}
	}
}
