package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#416 R215) dispatcher-level in-service gates for /api/v1/users/{id}:
// admin-semantic writes need an admin scope; avatar/timeline accept the
// owner; reads stay open (viewer-by-design).
func TestUserByIDDispatcherGates(t *testing.T) {
	h := &HTTPHandler{}
	target := uuid.New()
	caller := uuid.New()

	cases := []struct {
		name    string
		method  string
		action  string
		scopes  string
		userHdr string
		want    int
	}{
		{"delete non-admin", http.MethodDelete, "", "", caller.String(), http.StatusForbidden},
		{"patch non-admin", http.MethodPatch, "", "", caller.String(), http.StatusForbidden},
		{"lock non-admin", http.MethodPost, "lock", "", caller.String(), http.StatusForbidden},
		{"merge non-admin", http.MethodPost, "merge", "", caller.String(), http.StatusForbidden},
		{"deprovision non-admin", http.MethodPost, "deprovision", "", caller.String(), http.StatusForbidden},
		{"clone-template non-admin", http.MethodPost, "clone-template", "", caller.String(), http.StatusForbidden},
		{"verify-email non-admin", http.MethodPost, "verify-email", "", caller.String(), http.StatusForbidden},
		{"verify-email non-admin by id", http.MethodPost, "verify-email", "user", caller.String(), http.StatusForbidden},
		{"verify-email admin passes gate", http.MethodPost, "verify-email", "tenant:admin", caller.String(), -1},
		{"delete admin passes gate", http.MethodDelete, "", "tenant:admin", caller.String(), -1},
		{"lock admin passes gate", http.MethodPost, "lock", "platform:admin", caller.String(), -1},
		{"avatar non-owner non-admin", http.MethodPost, "avatar", "", caller.String(), http.StatusForbidden},
		{"timeline non-owner non-admin", http.MethodGet, "timeline", "", caller.String(), http.StatusForbidden},
		{"avatar owner passes gate", http.MethodPost, "avatar", "", target.String(), -1},
		{"timeline owner passes gate", http.MethodGet, "timeline", "", target.String(), -1},
		{"avatar admin passes gate", http.MethodPost, "avatar", "tenant:admin", caller.String(), -1},
		{"get user stays readable", http.MethodGet, "", "", caller.String(), -1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/v1/users/" + target.String()
			if tc.action != "" {
				path += "/" + tc.action
			}
			req := httptest.NewRequest(tc.method, path, strings.NewReader("{}"))
			req.Header.Set("X-Tenant-ID", uuid.New().String())
			req.Header.Set("X-User-ID", tc.userHdr)
			if tc.scopes != "" {
				req.Header.Set("X-Scopes", tc.scopes)
			}
			rr := httptest.NewRecorder()
			// Nil-dep handlers may panic once the gate passes; a panic means
			// the request reached the handler, i.e. the gate did NOT fire.
			gatePassed := func() (passed bool) {
				defer func() {
					if recover() != nil {
						passed = true
					}
				}()
				h.handleUserByID(rr, req)
				return rr.Code != http.StatusForbidden
			}
			passed := gatePassed()
			if tc.want == http.StatusForbidden && !passed {
				return // gate fired as required
			}
			if tc.want == http.StatusForbidden {
				t.Fatalf("expected gate 403, got %d: %s (#416)", rr.Code, rr.Body.String())
			}
			if !passed {
				t.Fatalf("gate must not fire, got %d: %s (#416)", rr.Code, rr.Body.String())
			}
		})
	}
}
