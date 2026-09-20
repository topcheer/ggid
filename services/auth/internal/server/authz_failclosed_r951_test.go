package server

// (#951 R56) authz/check fail-closed nail: policyCheckFn has ZERO
// assignment sites in the repo, so the fallback branch was the only live
// branch - and it answered allowed:true for read/list/view on ANY user_id
// (no policy evaluation, no tenant check, no caller-vs-target check) while
// the endpoint is OpenAPI-advertised as the Authz PDP. The unwired fallback
// must now deny EVERY action.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func r951CheckReq(action string) (*http.Request, uuid.UUID) {
	tid := uuid.New()
	target := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/authz/check",
		strings.NewReader(`{"user_id":"`+target.String()+`","resource":"users","action":"`+action+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(tenant.WithContext(req.Context(), &tenant.Context{TenantID: tid}))
	return req, target
}

// TestAuthzCheck_UnwiredPDP_DenyAllActions_R951: the OLD contract allowed
// read/list/view for any user (the fake-allow core); the unwired fallback
// must now deny EVERY action with the honest reason.
func TestAuthzCheck_UnwiredPDP_DenyAllActions_R951(t *testing.T) {
	h := &Handler{}
	for _, action := range []string{"read", "list", "view", "write", "admin", "delete"} {
		req, _ := r951CheckReq(action)
		w := httptest.NewRecorder()
		h.handleAuthzCheck(w, req)
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("action %s: decision endpoint must still answer 200, got %d body=%s", action, w.Code, body)
		}
		if !strings.Contains(body, `"allowed":false`) {
			t.Fatalf("action %s: unwired PDP must deny, got body=%s", action, body)
		}
		if !strings.Contains(body, "fail-closed") {
			t.Fatalf("action %s: reason must be the honest fail-closed one, got body=%s", action, body)
		}
	}
}

// TestAuthzCheck_WiredFnStillConsulted_R951: when a PDP IS wired, its
// verdict passes through (regression leg for the nil-branch change).
func TestAuthzCheck_WiredFnStillConsulted_R951(t *testing.T) {
	h := &Handler{}
	h.policyCheckFn = func(userID, resource, action string) (bool, string) {
		return true, "granted by wired PDP"
	}
	req, _ := r951CheckReq("read")
	w := httptest.NewRecorder()
	h.handleAuthzCheck(w, req)
	if !strings.Contains(w.Body.String(), `"allowed":true`) {
		t.Fatalf("wired PDP verdict must pass through, got body=%s", w.Body.String())
	}
}
