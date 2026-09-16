package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#796 R36) the joiner-flow handler must require an admin scope for BOTH
// methods - it previously ran with no gate at all, letting any authenticated
// user POST flows and GET the global (cross-tenant) store.
func TestJoinerFlow_AdminGate_R796(t *testing.T) {
	h := &HTTPHandler{}
	cases := []struct {
		name   string
		method string
		scopes string
		want   int
	}{
		{"GET no scope", http.MethodGet, "", http.StatusForbidden},
		{"POST no scope", http.MethodPost, "", http.StatusForbidden},
		{"GET user scope", http.MethodGet, "profile:read", http.StatusForbidden},
		{"GET tenant admin", http.MethodGet, "tenant:admin", http.StatusOK},
		{"GET platform admin", http.MethodGet, "platform:admin", http.StatusOK},
		{"GET mixed-case admin", http.MethodGet, "Tenant:Admin", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/v1/identity/flows", nil)
			if tc.scopes != "" {
				req.Header.Set("X-Scopes", tc.scopes)
			}
			rr := httptest.NewRecorder()
			h.handleJoinerFlow(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("got %d want %d body=%s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}
