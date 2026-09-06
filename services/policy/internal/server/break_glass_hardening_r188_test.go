package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#382 R188 sa-132/sa-134) policy break-glass create had NO scope gate,
// floor-only duration (100-year 'active' grants possible), client-sent
// Scope:'*', client-controlled PreAuthorized, and hardcoded
// admin_notified/audit_logged:true audit forgery. Pinned here.
func TestBreakGlassCreate_Hardening(t *testing.T) {
	s := &HTTPServer{}
	body := func(tpl string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/break-glass", strings.NewReader(tpl))
		req.Header.Set("Content-Type", "application/json")
		return req
	}

	cases := []struct {
		name   string
		scopes string
		body   string
		want   int
	}{
		{"no scope -> 403", "", `{"requester":"a","reason":"r","duration_hours":4}`, http.StatusForbidden},
		{"non-admin scope -> 403", "users:read", `{"requester":"a","reason":"r","duration_hours":4}`, http.StatusForbidden},
		{"zero hours -> 400", "tenant:admin", `{"requester":"a","reason":"r","duration_hours":0}`, http.StatusBadRequest},
		{"100-year hours -> 400", "platform:admin", `{"requester":"a","reason":"r","duration_hours":876000}`, http.StatusBadRequest},
		{"star scope -> 400", "tenant:admin", `{"requester":"a","reason":"r","duration_hours":4,"scope":"*"}`, http.StatusBadRequest},
		{"valid create -> 201", "tenant:admin", `{"requester":"a","reason":"r","duration_hours":4,"pre_authorized":true}`, http.StatusCreated},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := body(c.body)
			if c.scopes != "" {
				req.Header.Set("X-Scopes", c.scopes)
			}
			w := httptest.NewRecorder()
			s.handleBreakGlass(w, req)
			if w.Code != c.want {
				t.Fatalf("got %d, want %d (body: %s)", w.Code, c.want, w.Body.String())
			}
			if c.want == http.StatusCreated {
				// client-asserted pre_authorized must NOT survive, and the
				// forged admin_notified/audit_logged trues must be gone.
				if strings.Contains(w.Body.String(), "\"admin_notified\":true") || strings.Contains(w.Body.String(), "\"audit_logged\":true") {
					t.Fatalf("response must not claim forged notification/audit flags: %s", w.Body.String())
				}
				if !strings.Contains(w.Body.String(), "\"pre_authorized\":false") {
					t.Fatalf("pre_authorized must be server-controlled false, body: %s", w.Body.String())
				}
			}
		})
	}
}
