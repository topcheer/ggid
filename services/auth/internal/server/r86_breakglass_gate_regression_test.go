package server

// (#217 R86) regressions: break-glass activate/history require
// tenant:admin|platform:admin (both gateway axes missed the prefix) and the
// requester is derived ONLY from the JWT-verified X-User-ID - the body
// user_id override allowed forging compliance records attributed to any
// tenant user.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func bgReq(t *testing.T, method, path, body string, hdr map[string]string) *http.Request {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	tc := &ggidtenant.Context{TenantID: uuid.New(), IsolationLevel: ggidtenant.IsolationShared}
	return r.WithContext(ggidtenant.WithContext(r.Context(), tc))
}

func TestBreakGlass_AdminScopeRequired(t *testing.T) {
	h := &Handler{}
	// No X-Scopes: activate and history must 403.
	for _, tc := range []struct{ name, method, path, body string }{
		{"activate", http.MethodPost, "/api/v1/auth/break-glass/activate", `{"reason":"emergency"}`},
		{"history", http.MethodGet, "/api/v1/auth/break-glass/history", ""},
	} {
		w := httptest.NewRecorder()
		h.handleBreakGlass(w, bgReq(t, tc.method, tc.path, tc.body, nil))
		if w.Code != http.StatusForbidden {
			t.Errorf("#217 %s without admin scope: got %d, want 403", tc.name, w.Code)
		}
	}
	// With tenant:admin the gate passes (nil repo -> 200 empty payload).
	w := httptest.NewRecorder()
	h.handleBreakGlass(w, bgReq(t, http.MethodGet, "/api/v1/auth/break-glass/history", "",
		map[string]string{"X-Scopes": "tenant:admin"}))
	if w.Code == http.StatusForbidden {
		t.Error("#217 history with tenant:admin must pass the gate")
	}
}

func TestBreakGlass_ActivateRequesterFromVerifiedHeaderOnly(t *testing.T) {
	h := &Handler{} // breakGlassRepo nil -> 200 before persistence; validates parsing path
	victim := uuid.New()
	body := `{"reason":"emergency","user_id":"` + victim.String() + `"}`
	// No X-User-ID header: body user_id must NOT be honored anymore.
	w := httptest.NewRecorder()
	h.handleBreakGlassActivate(w, bgReq(t, http.MethodPost, "/api/v1/auth/break-glass/activate", body,
		map[string]string{"X-Scopes": "tenant:admin"}))
	if w.Code != http.StatusBadRequest {
		t.Errorf("#217 activate without X-User-ID (body user_id present): got %d, want 400 (body override removed)", w.Code)
	}
}
