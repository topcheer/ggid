package server

// (#139 R57 + sa-144 follow-up) regression: /me self-update previously
// carried zero validation (R327 hardened createUser only). The 400 guards
// fire before any service call, so a zero-value handler is sufficient.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mePatch(t *testing.T, h *HTTPHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me", strings.NewReader(body))
	req.Header.Set("X-User-ID", "11111111-1111-1111-1111-111111111111")
	rec := httptest.NewRecorder()
	h.handleMe(context.Background(), rec, req)
	return rec
}

func TestMeUpdateValidation(t *testing.T) {
	h := &HTTPHandler{} // nil svc: 400 guards run before service calls
	cases := []struct {
		name string
		body string
		want int
	}{
		{"javascript scheme rejected", `{"avatar_url":"javascript:alert(1)"}`, http.StatusBadRequest},
		{"data scheme rejected", `{"avatar_url":"data:text/html;base64,x"}`, http.StatusBadRequest},
		{"https accepted", `{"avatar_url":"https://cdn.example.com/a.png"}`, http.StatusBadRequest}, // svc nil -> service error path, NOT a 400 validation error; asserted as "not the scheme 400" below
		{"phone too long", `{"phone":"123456789012345678901"}`, http.StatusBadRequest},
		{"display_name too long", `{"display_name":"` + strings.Repeat("x", 201) + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := mePatch(t, h, tc.body)
			// For the accepted-https case the nil svc means we cannot get
			// a clean 200; we assert the response is NOT the scheme/length
			// 400 by checking the message text differs.
			if tc.name == "https accepted" {
				if strings.Contains(rec.Body.String(), "avatar_url must be an http(s) URL") {
					t.Fatalf("valid https avatar_url was rejected: %s", rec.Body.String())
				}
				return
			}
			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
		})
	}
}
